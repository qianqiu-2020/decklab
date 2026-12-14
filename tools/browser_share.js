'use strict';
const assert = require('node:assert/strict');

// Runs before the app's first access request. No share request reaches the demo server.
function installFixture() {
  const mode = sessionStorage.getItem('decklab-browser-share-mode') || 'protected';
  const station = 'https://station.example.test:8443';
  const local = 'http://127.0.0.1:8898';
  const original = window.fetch;
  const reply = (value, status = 200) => Response.json(value, {status});
  const dummy = () => 'fixture-' + Array.from(crypto.getRandomValues(new Uint8Array(18)),
    byte => byte.toString(16).padStart(2, '0')).join('');
  const webPaths = [];
  const grantSecrets = new Map();
  const grants = [];
  const fixture = window.shareFixture = {
    mode, station, local, web: [], issued: [], revoked: [], clipboardAttempts: 0, nativeCopies: 0, promptCalls: 0,
    get pathCount() { return webPaths.length; },
    linkMatches(field, index, selection) {
      try {
        const url = new URL(field.value);
        return url.origin === station && url.pathname === webPaths[index] && !url.search &&
          url.hash === (selection ? '#device=' + selection : '');
      } catch (_) { return false; }
    },
    configMatches(field, origin, id) {
      try {
        const entries = Object.entries(JSON.parse(field.value).mcpServers);
        const [[name, config]] = entries;
        return entries.length === 1 && name.startsWith('decklab-') && name.endsWith('-' + id) &&
          name === document.querySelector('#agent-share-service-name').textContent &&
          config.type === 'http' && config.url === origin + '/mcp' && grantSecrets.has(id) &&
          config.headers.Authorization === 'Bearer ' + grantSecrets.get(id);
      } catch (_) { return false; }
    },
    isPublicGrantList() {
      const list = document.querySelector('#agent-share-grants').textContent;
      return [...grantSecrets.values()].every(secret => !list.includes(secret));
    },
  };
  Object.defineProperty(navigator, 'clipboard', {configurable:true, value: {
    writeText(value) {
      fixture.clipboardAttempts++;
      if (fixture.allowClipboard) {
        fixture.copied = value;
        return Promise.resolve();
      }
      if (fixture.holdClipboard) {
        fixture.holdClipboard = false;
        return new Promise((_,reject) => { fixture.denyClipboard = () => reject(new Error('Fixture copy denied')); });
      }
      return Promise.reject(new Error('Fixture copy denied'));
    },
  }});
  const execCommand = document.execCommand.bind(document);
  document.execCommand = (command, ...args) => {
    if (command !== 'copy') return execCommand(command, ...args);
    fixture.nativeCopies++;
    return false;
  };
  window.prompt = () => { fixture.promptCalls++; return null; };
  window.fetch = async (input, options) => {
    const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
    if (url.pathname === '/api/access') {
      const access = await (await original(input, options)).json();
      const sharing = mode !== 'denied' && !fixture.denySharing;
      return reply({...access, default_language:'zh-CN', open_access:mode === 'open',
        share_enabled:sharing, agent_share_enabled:sharing, mcp_enabled:true,
        mcp_url:mode === 'foreign-mcp' ? '//other.example.test/mcp' : '/mcp',
        dedicated_https:true, public_origin:station, local_origin:local, lan_hosts:[], share_host_allowed:false});
    }
    if (url.pathname === '/api/devices' && mode === 'protected') {
      const inventory = await (await original(input, options)).json();
      const board = inventory.devices.find(device => device.key === 'demo-k1');
      fixture.connection = board?.connection_id;
      inventory.devices = inventory.devices.map(device => device === board ?
        {...board, serial:'', state:'pending', info:{}} : device);
      return reply(inventory);
    }
    if (url.pathname === '/api/share-link') {
      fixture.web.push(options?.method === 'POST' && !options.body && !url.search);
      if (fixture.badPath) return reply({path:'//other.example.test/share/outside'});
      const path = '/share/' + dummy();
      webPaths.push(path);
      fixture.shareStarted = Date.now();
      const duration = fixture.expiry || 86400;
      if (fixture.holdWeb) {
        fixture.holdWeb = false;
        return new Promise(resolve => { fixture.finishWeb = () => resolve(reply({path,expires_in:duration})); });
      }
      return reply({path, expires_in:duration});
    }
    if (url.pathname === '/api/agent-grants') return reply({grants});
    if (url.pathname === '/api/agent-share') {
      const body = JSON.parse(options.body);
      const grant = {id:'fixture-' + (grants.length + 1), ...body, actor:'Fixture user',
        created:1735689600, expires:0, revoked:false};
      const token = dummy();
      fixture.issued.push(body);
      grants.push(grant);
      grantSecrets.set(grant.id, token);
      if (fixture.holdNext) {
        fixture.holdNext = false;
        return new Promise(resolve => { fixture.finishGrant = () => resolve(reply({grant, token})); });
      }
      return reply({grant, token});
    }
    if (url.pathname === '/api/agent-revoke') {
      const {id} = JSON.parse(options.body);
      const grant = grants.find(item => item.id === id);
      if (!grant) return reply({error:'Unknown fixture grant'}, 404);
      fixture.revoked.push(id);
      grant.revoked = true;
      return reply({sessions_closed:true});
    }
    return original(input, options);
  };
}

module.exports = async function checkShare({evaluate, rpc, until}) {
  const by = selector => `document.querySelector(${JSON.stringify(selector)})`;
  const click = selector => evaluate(`${by(selector)}.click()`);
  const selected = selector => evaluate(`${by(selector)}.value`);
  const status = (selector, value) => `${by(selector)}?.textContent.includes(${JSON.stringify(value)})`;
  const wait = (expression, label) => until(() => evaluate(expression), label);
  const check = async (expression, label) => assert.equal(await evaluate(expression), true, label);
  const change = (selector, value, event = 'change') => evaluate(`(() => {
    const field = ${by(selector)};
    field.value = ${JSON.stringify(value)};
    field.dispatchEvent(new Event(${JSON.stringify(event)}, {bubbles:true}));
  })()`);
  const menu = async (id, action) => {
    if (!await evaluate(`${by('#' + id)}.matches(':popover-open')`)) await click(`[popovertarget="${id}"]`);
    await click(action);
  };
  const board = async key => {
    await click(`#grid > .dev[data-key="${key}"]`);
    await wait(`${by(`#grid > .dev.sel[data-key="${key}"]`)} && !${by('#detail')}.hidden`, 'selected share board');
  };
  const reload = async mode => {
    const stamp = await evaluate(`sessionStorage.setItem('decklab-browser-share-mode', ${JSON.stringify(mode)}); performance.timeOrigin`);
    await rpc('Page.reload');
    await wait(`performance.timeOrigin !== ${stamp} && window.shareFixture?.mode === ${JSON.stringify(mode)} &&
      document.querySelectorAll('#grid > .dev').length === 3 && document.readyState === 'complete'`, 'share controls loaded in a fresh document');
  };
  const fallback = `Array.from(document.querySelectorAll('#share-status input, #device-share-status input'))
    .find(field => field.readOnly && field.checkVisibility())`;
  const hasOutput = `!${by('#agent-share-text')}?.hidden && !!${by('#agent-share-text')}?.value`;
  const output = by('#agent-share-text');
  const endpoint = by('#agent-share-endpoint');
  const grantList = by('#agent-share-grants');
  const close = () => click('#agent-share-close');
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  const refreshSharing = async enabled => {
    await evaluate(`shareFixture.denySharing = ${!enabled}`);
    await wait(`(() => {
      document.dispatchEvent(new Event('visibilitychange'));
      return ${by('#b-agent-share-all')}.disabled === ${!enabled};
    })()`, enabled ? 'sharing permission returns' : 'sharing permission is removed');
  };
  const {identifier} = await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`(${installFixture})()`});

  try {
    await reload('protected');
    await wait(`!${by('#b-share')}.hidden && !${by('#b-agent-share-all')}.disabled`, 'protected share and agent entries');
    await menu('platform-menu', '#b-share');
    await wait(`${status('#share-status', '24 小时有效')} && !!(${fallback})`, 'full site share and selected HTTP copy fallback');
    await check(`(() => { const field = ${fallback}; return shareFixture.linkMatches(field, 0, '') &&
      document.activeElement === field && field.selectionStart === 0 && field.selectionEnd === field.value.length; })()`,
    'web share is an origin-constrained link with a manually selected copy field');

    await board('demo-k3');
    await check(`${status('#b-device-share', '全站权限')} && ${by('#b-device-share')}.title.includes('全部设备')`,
      'a device shortcut explicitly says that web permission is site-wide');
    await menu('device-menu', '#b-device-share');
    await wait(`(() => { const field = ${fallback}; return !!field && shareFixture.linkMatches(field, 1, 'DEMO-002'); })()`,
      'device shortcut has the selected board hash');
    await check(`shareFixture.web.length === 2 && shareFixture.web.every(Boolean) && shareFixture.promptCalls === 0`,
      'both links request the same site-wide grant and never put it into prompt');
    await evaluate('shareFixture.badPath = true');
    await menu('device-menu', '#b-device-share');
    await wait(`${status('#device-share-status', '分享失败')} && !(${fallback})`, 'reject a returned link on another origin');
    await evaluate('shareFixture.badPath = false; shareFixture.expiry = 3661');
    await menu('device-menu', '#b-device-share');
    await wait(`${status('#device-share-status', '有效期至')} && !!(${fallback})`, 'custom share has an absolute expiry');
    await check(`(() => {
      const label = ${by('#device-share-status')}.textContent;
      const now = Date.now();
      for (let then = shareFixture.shareStarted; then <= now + 1000; then += 1000) {
        if (label.includes(new Date(then + shareFixture.expiry * 1000).toLocaleString('zh-CN'))) return true;
      }
      return false;
    })()`, 'custom share expiry uses the returned duration');

    await evaluate('shareFixture.holdWeb = true');
    await menu('device-menu', '#b-device-share');
    await wait(`!!shareFixture.finishWeb && ${by('#b-device-share')}.disabled`, 'hold the former device share reply');
    await board('demo-k1');
    await check(`!${by('#b-device-share')}.disabled && !(${fallback})`, 'switching boards leaves the new share action ready');
    const newPathIndex = await evaluate('shareFixture.pathCount');
    await menu('device-menu', '#b-device-share');
    await wait(`(() => { const field = ${fallback}; return !!field && shareFixture.linkMatches(field, ${newPathIndex}, 'demo-k1'); })()`,
      'the new board receives its own default link');
    const newCopyCount = await evaluate('shareFixture.clipboardAttempts');
    await evaluate('shareFixture.finishWeb()');
    await paint();
    await check(`shareFixture.clipboardAttempts === ${newCopyCount} && shareFixture.linkMatches((${fallback}), ${newPathIndex}, 'demo-k1')`,
      'a late web receipt neither copies the old URL nor replaces the current fallback');

    await evaluate('shareFixture.holdClipboard = true');
    await menu('device-menu', '#b-device-share');
    await wait('!!shareFixture.denyClipboard', 'hold the current native Clipboard result');
    const nativeCopies = await evaluate('shareFixture.nativeCopies');
    await board('demo-k3');
    await evaluate('shareFixture.denyClipboard()');
    await paint();
    await check(`!(${fallback}) && shareFixture.nativeCopies === ${nativeCopies} &&
      !${by('#b-device-share')}.disabled && !${by('#device-share-status')}.textContent`,
      'a rejected copy cannot select the previous board link after a switch');

    await click('#b-agent-share');
    await wait(`${by('#agent-share-dialog')}.open && ${status('#agent-share-hint', '全部设备')} &&
      ${endpoint}.value === shareFixture.station + '/mcp'`, 'selected device grant uses the station MCP address');
    assert.equal(await selected('#agent-share-scope'), 'all');
    const prompt = by('#agent-share-prompt');
    await check(`${prompt}.checkVisibility() && ${prompt}.value.includes('DEMO-002') &&
      ${prompt}.value.includes('list_devices') && !${prompt}.value.includes('mcpServers')`, 'device instructions are visible before copying or issuing');
    await click('#agent-share-copy-prompt');
    await wait(`${prompt}?.value.includes('DEMO-002') && ${prompt}.value.includes('list_devices')`, 'copy the existing-connection instructions');
    await check(`!${prompt}.value.includes('mcpServers') && shareFixture.issued.length === 0`, 'instructions alone issue no grant');
    await change('#agent-share-url', 'https://other.example.test:8443', 'input');
    await wait(`${by('#agent-share-create')}.disabled && !${endpoint}.value`, 'reject a forged agent address outside the configured station');
    await click('#agent-share-create');
    await change('#agent-share-url', 'https://station.example.test:8443/unexpected', 'input');
    await wait(`${by('#agent-share-create')}.disabled && !${endpoint}.value`, 'reject a path embedded in the station origin');
    await check('shareFixture.issued.length === 0', 'reject foreign address before creating any grant');
    await change('#agent-share-address-mode', 'local');
    await wait(`${endpoint}.value === shareFixture.local + '/mcp' && !${by('#agent-share-create')}.disabled`, 'switch to local MCP');
    await click('#agent-share-copy-endpoint');
    await wait(status('#agent-share-status', '手动复制'), 'local endpoint can be manually copied');
    await check(`document.activeElement === ${endpoint} && ${endpoint}.selectionStart === 0 &&
      ${endpoint}.selectionEnd === ${endpoint}.value.length`, 'local endpoint fallback selects the complete address');
    await evaluate('shareFixture.allowClipboard = true');
    await click('#agent-share-create');
    await wait(`${hasOutput} && shareFixture.configMatches(${output}, shareFixture.local, 'fixture-1') &&
      ${grantList}.querySelectorAll('.agent-grant').length === 1`, 'generated Streamable HTTP config and grant record');
    await check(`shareFixture.issued[0].scope === 'all' && shareFixture.issued[0].serial === '' &&
      ${prompt}.value.includes('DEMO-002') && ${prompt}.value.includes(${output}.value) &&
      Object.keys(shareFixture.issued[0]).length === 2 && shareFixture.isPublicGrantList()`, 'workstation token plus a board-specific prompt and importable JSON');
    await check(`shareFixture.copied === ${prompt}.value && ${status('#agent-share-status', '已自动复制')} &&
      ${status('#agent-share-prompt-help', '粘贴到 AI 对话')}`, 'the exact automatically copied text remains visible with paste instructions');
    await click('#agent-share-copy-prompt');
    await check(`shareFixture.copied === ${prompt}.value && !${prompt}.value.includes('mcpServers')`,
      'the preview follows the prompt-only action');
    await evaluate('shareFixture.allowClipboard = false');
    await change('#agent-share-address-mode', 'lan');
    await wait(`shareFixture.configMatches(${output}, shareFixture.station, 'fixture-1')`, 'reuse the grant when switching addresses');
    await evaluate(`shareFixture.firstConfig = JSON.parse(${output}.value).mcpServers`);
    await click('#agent-share-copy');
    await wait(status('#agent-share-status', '手动复制'), 'failed Agent clipboard allows manual copy');
    await check(`document.activeElement === ${prompt} && ${prompt}.selectionStart === 0 &&
      ${prompt}.selectionEnd === ${prompt}.value.length`, 'manual copy selects the full prompt and config');
    await click('#agent-share-grants .agent-grant button');
    await wait(`${status('#agent-share-status', '相关终端会话已关闭')} && !(${hasOutput}) &&
      !!${grantList}.querySelector('.agent-grant.revoked')`, 'revoked grant hides its config and records session closure');
    await check(`shareFixture.revoked[0] === 'fixture-1' && ${endpoint}.checkVisibility() &&
      !${grantList}.querySelector('.agent-grant.revoked button') && ${prompt}.value.includes('DEMO-002') &&
      !${prompt}.value.includes('mcpServers')`, 'revocation removes the credential from the visible prompt');
    await close();

    await board('demo-k1');
    await click('#b-agent-share');
    await change('#agent-share-scope', 'device');
    await wait(`${status('#agent-share-hint', '当前串口连接')} && !${by('#agent-share-create')}.disabled`, 'online anonymous serial can be shared');
    await click('#agent-share-create');
    await wait(`${hasOutput} && shareFixture.configMatches(${output}, shareFixture.station, 'fixture-2')`, 'connection grant uses current station address');
    await check(`(() => {
      const second = JSON.parse(${output}.value).mcpServers;
      const entries = Object.values({...shareFixture.firstConfig, ...second});
      return entries.length === 2 && entries[0].url === entries[1].url &&
        entries[0].headers.Authorization !== entries[1].headers.Authorization;
    })()`, 'two scoped grants coexist under separate names on the same MCP endpoint');
    await check(`!!shareFixture.connection && shareFixture.issued[1].scope === 'connection' && shareFixture.issued[1].key === 'demo-k1' &&
      shareFixture.issued[1].connection_id === shareFixture.connection && !('serial' in shareFixture.issued[1])`,
    'anonymous grant is pinned to its exact live attachment');
    await evaluate(`shareFixture.closedConfig = ${output}; shareFixture.closedCopy = ${by('#agent-share-copy')};`);
    await refreshSharing(false);
    await check(`!${by('#agent-share-dialog')}.open && ${by('#b-share')}.hidden && !(${fallback})`,
      'losing sharing access retires both share views');
    await check(`!shareFixture.closedConfig.isConnected && !shareFixture.closedConfig.value`, 'closing erases the detached config field');
    await check(`(() => {
      const count = shareFixture.clipboardAttempts;
      shareFixture.closedCopy.click();
      return count === shareFixture.clipboardAttempts;
    })()`, 'the detached dialog action cannot copy a former grant');
    await refreshSharing(true);

    await menu('platform-menu', '#b-agent-share-all');
    await wait(`${by('#agent-share-scope')}.value === 'all' && ${status('#agent-share-hint', '全部设备')}`, 'platform Agent entry defaults to all devices');
    await evaluate('shareFixture.holdNext = true');
    await click('#agent-share-create');
    await wait(`!!shareFixture.finishGrant && ${by('#agent-share-scope')}.disabled`, 'hold an in-flight all-device grant');
    await check(`shareFixture.issued[2].scope === 'all' && !shareFixture.issued[2].serial &&
      !shareFixture.issued[2].connection_id`, 'all-device request supplies no target restriction');
    await close();
    await board('demo-k3');
    await click('#b-agent-share');
    await change('#agent-share-scope', 'device');
    await wait(`${status('#agent-share-hint', 'DEMO-002')} && !${by('#agent-share-create')}.disabled`, 'reopen with a different device scope');
    const copiesBefore = await evaluate('shareFixture.clipboardAttempts');
    await evaluate('shareFixture.finishGrant()');
    await paint();
    await check(`!(${hasOutput}) && ${status('#agent-share-hint', 'DEMO-002')} &&
      shareFixture.clipboardAttempts === ${copiesBefore} && shareFixture.promptCalls === 0`,
    'a late response neither replaces the new device nor reaches the clipboard');
    await close();

    await menu('platform-menu', '#b-agent-share-all');
    await evaluate('shareFixture.allowClipboard = true');
    await click('#agent-share-create');
    await wait(`${hasOutput} && shareFixture.copied === ${prompt}?.value`, 'station instructions match the clipboard');
    await check(`shareFixture.copied.includes('list_devices') && !shareFixture.copied.includes('DEMO-002') &&
      shareFixture.copied.includes(${output}.value) && !${by('#agent-share-copy-prompt')}`,
      'station onboarding defers board selection until requested');
    await click('#agent-share-dialog details summary');
    await click('#agent-share-copy-json');
    await check(`shareFixture.copied === ${output}.value`, 'JSON-only copy is directly importable');
    await click('#agent-share-copy');
    await check(`shareFixture.copied === ${prompt}.value && shareFixture.issued.length === 4`,
      'copying the instructions again reuses the grant');
    await close();

    await reload('foreign-mcp');
    await wait(`!${by('#b-agent-share-all')}.disabled`, 'wrong MCP path advertised by the simulated station');
    await menu('platform-menu', '#b-agent-share-all');
    await wait(`${by('#agent-share-create')}.disabled && !${endpoint}.value &&
      ${by('#agent-share-mcp-status')}.checkVisibility()`, 'do not render a foreign MCP endpoint');
    await click('#agent-share-create');
    await check('shareFixture.issued.length === 0 && shareFixture.clipboardAttempts === 0', 'foreign MCP path cannot receive a grant');
    await close();

    await reload('open');
    await wait(`!${by('#b-share')}.hidden`, 'open station sharing enabled');
    await menu('platform-menu', '#b-share');
    await wait(`${status('#share-status', '工位链接已生成')} && !!(${fallback})`, 'open station receives a direct share link');
    await check(`(${fallback}).value === shareFixture.station + '/' && shareFixture.web.length === 0 && shareFixture.promptCalls === 0`,
      'an open station neither requests a web token nor uses prompt');
    await menu('platform-menu', '#b-agent-share-all');
    await wait(status('#agent-share-hint', 'MCP 调用仍需令牌'), 'MCP token requirements persist for an open station');
    await close();

    await reload('denied');
    await board('demo-k3');
    await wait(`!${by('#b-device-share')}.hidden && ${by('#b-device-share')}.disabled`, 'board link correctly shows access denied');
    await check(`${by('#b-share')}.hidden && ${by('#b-agent-share-all')}.disabled && ${by('#b-agent-share')}.disabled &&
      shareFixture.web.length === 0 && shareFixture.issued.length === 0`, 'unprivileged access cannot create either grant');
    console.log('ok - web share and Agent access, scoped grants, trusted endpoints, copy fallback, revocation and stale replies');
  } finally {
    await rpc('Page.removeScriptToEvaluateOnNewDocument', {identifier});
    await evaluate("sessionStorage.removeItem('decklab-browser-share-mode')");
  }
};
