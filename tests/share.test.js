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
  const context = {
    document, location:new URL(origin), URL, TextDecoder, TextEncoder,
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
    document, context, byId, copied, controls, grants, requests,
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

async function caseAuthorGrant() {
  const id = '0123456789abcdef';
  async function mount(options = {}) {
    const f = await fixture({}, station);
    const {context, document} = f;
    const log = [];
    const host = document.createElement('div');
    document.body.appendChild(host);
    if (!options.clipboard) context.showSaveFilePicker = async () => {
      log.push('pick');
      if (options.picking) await options.picking.promise;
      if (options.cancel) throw {name:'AbortError'};
      return {
        getFile:async () => ({size:options.size || 0}),
        createWritable:async () => ({
          async write(data) { log.push('write'); options.data = data; },
          async close() {
            if (options.fail) throw new Error('storage unavailable');
            log.push('close');
          },
          async abort() { log.push('abort'); },
        }),
      };
    };
    async function request(url, body) {
      if (url === '/api/team-test-cases?view=authoring&action=script&case_code=OS_TEST_0001') {
        assert.equal(body,undefined);
        if (options.read) await options.read.promise;
        return options.main;
      }
      if (url === '/api/agent-share') {
        assert.equal(body.scope, 'team-cases');
        assert.equal(body.role, options.boards ? 'debugger' : 'author');
        options.body = JSON.parse(JSON.stringify(body));
        log.push('issue');
        if (options.pending) await options.pending.promise;
        return {grant:{...body,id,created:100,expires:3700,...options.reply},token:token(id)};
      }
      assert.equal(url, '/api/agent-revoke');
      assert.equal(body.id, id);
      log.push('revoke');
      if (options.lost) throw new Error('lost response');
      return {id,ok:true};
    }
    const paint = () => context.preact.render(view(),host);
    const view = context.caseAuthorAccess(request, () => !options.closed, paint, () => options.boards);
    paint();
    await f.click('team-ai-access');
    if (options.boards) f.change('team-ai-mode','debugger');
    else await f.click('team-ai-grant');
    return {...f,log,host};
  }

  for (const opts of [{cancel:true}, {size:40}]) {
    const f = await mount(opts);
    assert.deepEqual(f.log, ['pick']);
    assert.match(f.host.textContent, /未签发/);
  }
  const options = {};
  const saved = await mount(options);
  assert.deepEqual(saved.log, ['pick','issue','write','close']);
  assert.equal(saved.copied.length, 0);
  assert.equal(saved.host.textContent.includes(token(id)), false);
  const server = JSON.parse(options.data).mcpServers.decklab_cases;
  assert.deepEqual(server, {type:'http',url:station+'/mcp',headers:{Authorization:'Bearer '+token(id)}});
  await saved.click('team-ai-grant');
  assert.equal(saved.log.at(-1), 'revoke');
  assert.match(saved.host.textContent, /已撤销/);

  for (const lost of [false,true]) {
    const f = await mount({fail:true,lost});
    assert.deepEqual(f.log, ['pick','issue','write','abort','revoke']);
    assert.match(f.host.textContent, lost ? /操作未确认/ : /已撤销/);
    assert.equal(f.copied.length, 0);
  }
  const delayed = {pending:deferred()};
  const closed = await mount(delayed);
  delayed.closed = true;
  delayed.pending.resolve();
  await tick();
  assert.deepEqual(closed.log, ['pick','issue','revoke']);

  const copied = await mount({clipboard:true});
  assert.deepEqual(copied.log, ['issue']);
  assert.equal(copied.copied[0], options.data);
  assert.equal(copied.host.textContent.includes(token(id)), false);

  const target = {...boardA,alive:true,connection_id:'live-a'};
  const boards = [target, {...boardB,alive:true,connection_id:'port',management_mode:'port'},
    {...boardB,alive:true,connection_id:'unverified',needs_provisioning:true},
    {...boardB,alive:true,connection_id:'degraded',registry_degraded:true},
    {...boardB,alive:true,connection_id:'duplicate'}, {...boardB,key:'alternate',alive:true,connection_id:'second'},
    {...boardB,alive:false,connection_id:'absent'}, {...boardB,alive:true,connection_id:''}];
  function confirm(f) {
    const input = f.byId('team-ai-confirm');
    assert.equal(input.disabled,false);
    input.checked = true;
    input.emit('change');
  }
  const opts = {boards};
  const debug = await mount(opts);
  assert.equal(debug.byId('team-ai-grant').disabled,true);
  assert.equal(debug.byId('team-ai-script').disabled,true);
  assert.deepEqual(debug.byId('team-ai-board').children.map(b=>b.value),['','SN-A']);
  debug.change('team-ai-board','SN-A');
  assert.equal(debug.byId('team-ai-grant').disabled,true);
  confirm(debug);
  await debug.click('team-ai-grant');
  assert.deepEqual(debug.log,['pick','issue','write','close']);
  assert.deepEqual(opts.body,{scope:'team-cases',role:'debugger',name:'TitanX · AI 单板调试',confirmed:true,
    serial:'SN-A',key:'board-a',connection_id:'live-a'});
  assert.equal(opts.data,options.data);
  await debug.click('team-ai-grant');
  assert.equal(debug.log.at(-1),'revoke');
  assert.equal(debug.byId('team-ai-mode').value,'author');

  const content = '#!/bin/sh\n# @case.target pc\necho "##CASE_RESULT##"  \n';
  const digest = createHash('sha256').update(content).digest('hex');
  async function file(f, data, delayed) {
    let hashing;
    f.context.crypto = {subtle:{digest(...args) {
      hashing = webcrypto.subtle.digest(...args);
      return hashing;
    }}};
    const item = f.byId('team-ai-script');
    item.files = [{size:data.length,arrayBuffer:async () => {
      if (delayed) await delayed.promise;
      return Buffer.from(data);
    }}];
    item.emit('change');
    await tick();
    if (hashing) { await hashing; await tick(); }
  }
  const main = {case_code:'OS_TEST_0001',engine:'shell',target:'pc',content,found:true,content_sha:digest};
  const published = {boards,main};
  const remote = await mount(published);
  assert.equal(remote.byId('team-ai-main').disabled,true);
  remote.change('team-ai-board','SN-A');
  remote.change('team-ai-code',main.case_code,'input');
  let hashing;
  remote.context.crypto = {subtle:{digest(...args) {
    hashing = webcrypto.subtle.digest(...args);
    return hashing;
  }}};
  async function readMain(overrides = {}) {
    hashing = undefined;
    published.main = {...main,...overrides};
    await remote.click('team-ai-main');
    if (hashing) { await hashing; await tick(); }
  }
  for (const error of [{found:false},{target:'board'},{case_code:'OTHER'},{engine:'titan'},{content:content+' '}]) {
    await readMain(error);
    assert.equal(remote.byId('team-ai-confirm').disabled,true);
    assert.equal(remote.host.textContent.includes(content),false);
    assert.equal(remote.byId('team-ai-grant').disabled,true);
  }
  published.read = deferred();
  await readMain();
  remote.change('team-ai-code','OTHER','input');
  published.read.resolve();
  await tick();
  assert.equal(remote.host.textContent.includes(digest),false);
  remote.change('team-ai-code',main.case_code,'input');
  confirm(remote);
  await readMain();
  assert.equal(remote.byId('team-ai-preview').textContent,content);
  assert.equal(remote.byId('team-ai-grant').disabled,true,'a new script must be confirmed again');
  confirm(remote);
  await remote.click('team-ai-grant');
  assert.deepEqual(remote.log,['pick','issue','write','close']);
  assert.equal(published.body.pc_script_sha256,digest);
  assert.equal(published.body.case_code,main.case_code);
  assert.equal(JSON.stringify(published.body).includes('##CASE_RESULT##'),false);
  assert.equal(remote.host.textContent.includes(content),false);

  const host = await mount(opts);
  host.change('team-ai-board','SN-A');
  host.change('team-ai-code','bad.code','input');
  assert.equal(host.byId('team-ai-confirm').disabled,true);
  host.change('team-ai-code','OS_TEST_0001','input');
  assert.equal(host.byId('team-ai-script').disabled,false);
  for (const invalid of [Buffer.from([255]),content.replace('# @case.target pc','# @case.target board\n# @case.target pc'),
    content.replace('# @case.target pc','\n'.repeat(19)+'# @case.target pc')]) {
    await file(host,invalid);
    assert.equal(host.byId('team-ai-confirm').disabled,true);
    assert.equal(host.byId('team-ai-grant').disabled,true);
  }
  const obsolete = deferred();
  await file(host,content,obsolete);
  assert.equal(host.byId('team-ai-confirm').disabled,true);
  host.change('team-ai-code','OS_TEST_0002','input');
  obsolete.resolve();
  await tick();
  assert.equal(host.host.textContent.includes(digest),false);
  confirm(host);
  await file(host,content.replace(/\n/g,'\r\n')+'\r\n');
  assert.equal(host.host.textContent.includes(digest),true);
  assert.equal(host.byId('team-ai-grant').disabled,true);
  confirm(host);
  await host.click('team-ai-grant');
  assert.equal(opts.body.pc_script_sha256,digest);
  assert.equal(opts.body.case_code,'OS_TEST_0002');
  assert.equal(host.host.textContent.includes('##CASE_RESULT##'),false);
  assert.equal(JSON.stringify(opts.body).includes('##CASE_RESULT##'),false);
  assert.equal(host.host.textContent.includes(token(id)),false);
  assert.deepEqual(host.log,['pick','issue','write','close']);
  host.grants.push({...opts.body,id,actor:'Test',created:100,expires:3700});
  await host.click('b-agent-share');
  assert.match(host.byId('agent-share-grants').textContent,/单板调试 · SN SN-A · OS_TEST_0002 · 上位机 SHA-256 /);

  for (const reply of [{role:'author'},{serial:'SN-B'},{case_code:'ANOTHER'},{pc_script_sha256:digest}]) {
    const mismatch = await mount({boards,reply});
    mismatch.change('team-ai-board','SN-A');
    confirm(mismatch);
    await mismatch.click('team-ai-grant');
    assert.deepEqual(mismatch.log,['pick','issue','revoke']);
    assert.equal(mismatch.copied.length,0);
  }
  for (const step of ['picking','pending']) {
    const changed = {boards,[step]:deferred()};
    const f = await mount(changed);
    f.change('team-ai-board','SN-A');
    confirm(f);
    await f.click('team-ai-grant');
    changed.boards = [{...target,connection_id:'reconnected'}];
    changed[step].resolve();
    await tick();
    assert.deepEqual(f.log,step === 'picking' ? ['pick'] : ['pick','issue','revoke']);
    assert.equal(f.byId('team-ai-grant').disabled,true);
    assert.match(f.host.textContent,/板卡连接已变化/);
  }
  const hidden = {boards,pending:deferred()};
  const leaving = await mount(hidden);
  leaving.change('team-ai-board','SN-A');
  confirm(leaving);
  await leaving.click('team-ai-grant');
  await leaving.click('team-ai-close');
  hidden.pending.resolve();
  await tick();
  assert.deepEqual(leaving.log,['pick','issue','revoke']);
  await leaving.click('team-ai-access');
  assert.equal(leaving.byId('team-ai-mode').value,'author');
}

async function main() {
  await caseAuthorGrant();
  await grantLifecycle();
  await stationGrantInstructions();
  await grantRaces();
  await pageLinkRaces();
  await originAndAccess();
  await namedCollaborator();
  console.log('ok - share links, scoped Streamable HTTP grants, address rules, revocation and asynchronous clipboard isolation');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
