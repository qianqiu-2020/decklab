'use strict';
const assert = require('node:assert/strict');

module.exports = async function workbenchActions({evaluate, rpc, until}) {
  const selector = name => 'document.querySelector(' + JSON.stringify(name) + ')';
  const menuTrigger = '[popovertarget="platform-menu"]';
  const controls = ['#b-image-store', '#b-station-cases', menuTrigger, '#b-shortcuts', '#b-settings', '#language-select',
    '#platform-menu', '#web-share-platform-controls'];
  const nodes = JSON.stringify(controls) + '.map(id=>document.querySelector(id))';
  const focused = name => evaluate('document.activeElement === ' + selector(name));
  async function key(name) {
    const code = {Enter:13, Escape:27, Tab:9}[name];
    const details = {key:name, code:name, windowsVirtualKeyCode:code, nativeVirtualKeyCode:code};
    const text = name === 'Enter' ? {text:'\r', unmodifiedText:'\r'} : {};
    await rpc('Input.dispatchKeyEvent', {...details, ...text, type:'keyDown'});
    await rpc('Input.dispatchKeyEvent', {...details, type:'keyUp'});
  }
  async function open(trigger, condition) {
    await evaluate(selector(trigger) + '.focus()');
    await key('Enter');
    await until(() => evaluate(condition), trigger + ' opens from the keyboard');
  }
  async function escape(trigger, condition) {
    await key('Escape');
    await until(() => evaluate(condition), trigger + ' closes on Escape');
    assert.equal(await focused(trigger), true, trigger + ' regains focus');
  }

  await until(() => evaluate('!!' + selector('#b-station-cases')), 'station case launcher');
  assert.deepEqual(await evaluate('Array.from(document.querySelector("#workbench-actions").children, n => n.id || n.getAttribute("popovertarget"))'),
    ['b-image-store', 'b-station-cases', 'platform-menu', 'b-shortcuts', 'b-settings']);
  await evaluate('window.workbenchProof=' + nodes + '; void 0');

  const menu = selector('#platform-menu');
  await open(menuTrigger, menu + '.matches(":popover-open")');
  await until(() => evaluate(selector(menuTrigger) + '.getAttribute("aria-expanded")==="true"'), 'share expanded state');
  await key('Tab');
  assert.equal(await evaluate(menu + '.contains(document.activeElement)'), true, 'Tab enters the open share menu');
  await escape(menuTrigger, '!' + menu + '.matches(":popover-open")');
  await open('#b-shortcuts', selector('#device-shortcuts') + '.open');
  await escape('#b-shortcuts', '!' + selector('#device-shortcuts') + '.open');
  await open('#b-image-store', selector('#image-store-dialog') + '.open');
  await escape('#b-image-store', '!' + selector('#image-store-dialog') + '.open');
  await open('#b-station-cases', selector('#board-tests-dialog') + '.open');
  await escape('#b-station-cases', '!' + selector('#board-tests-dialog') + '.open');

  await evaluate('(() => { const field = ' + selector('#language-select') + '; field.focus(); field.value="en"; ' +
    'field.dispatchEvent(new Event("change",{bubbles:true})); })()');
  await until(() => evaluate('document.documentElement.lang==="en" && ' + selector('#b-settings') + '.textContent.includes("System settings")'),
    'language selection updates the rendered launcher');
  assert.equal(await focused('#language-select'), true);
  assert.equal(await evaluate('localStorage.getItem("decklab-language")'), 'en');
  assert.equal(await evaluate('workbenchProof.every((node,i)=>node===(' + nodes + ')[i])'), true);

  await evaluate('(() => { window.workbenchSettingsFetch=window.fetch; window.workbenchSettingsReads=0; ' +
    'window.fetch=function(url,options){ if(new URL(url,location.href).pathname!=="/api/settings") return workbenchSettingsFetch(url,options); ' +
    'workbenchSettingsReads++; return new Promise(resolve=>{window.releaseWorkbenchSettings=()=>resolve(workbenchSettingsFetch(url,options));}); }; })()');
  try {
    const settings = selector('#b-settings');
    await open('#b-settings', settings + '.getAttribute("aria-disabled")==="true" && !!window.releaseWorkbenchSettings');
    assert.equal(await focused('#b-settings'), true, 'loading does not steal keyboard focus');
    await key('Enter');
    assert.equal(await evaluate('workbenchSettingsReads'), 1, 'only one settings request can be in flight');
    await evaluate('releaseWorkbenchSettings()');
    await until(() => evaluate('!!document.querySelector(".settings-dialog[open]")'), 'settings load completes');
    await escape('#b-settings', '!document.querySelector(".settings-dialog[open]")');
  } finally {
    await evaluate('window.fetch=workbenchSettingsFetch; DeckLabI18n.setLocale("zh-CN")');
  }

  await evaluate(`(() => {
    window.manageFetch = window.fetch;
    window.manageCopy = DeckLabUI.copyText;
    window.fetch = async function(url, options) {
      if (url === '/api/settings' && !options) {
        const snapshot = await manageFetch(url).then(response => response.json());
        return Response.json({...snapshot, local_password_copy_available:true});
      }
      if (url === '/api/plugins/board-control') {
        return Response.json({error:'远程安装插件前，请先设置并应用主访问密码。', code:'owner-password-required'}, {status:403});
      }
      if (url === '/api/access-password' && options?.method === 'POST') {
        if (Object.keys(JSON.parse(options.body)).length) return Response.json({error:'unexpected fields'}, {status:400});
        return Response.json({password:'fixture-admin-password'});
      }
      return manageFetch(url, options);
    };
    DeckLabUI.copyText = text => { window.copiedFixturePassword = text; return true; };
  })()`);
  try {
    await open('#b-settings', '!!document.querySelector("#settings-tab-plugins")');
    await evaluate(selector('#settings-tab-plugins') + '.click()');
    const configure = selector('#settings-panel-plugins [role=alert] button');
    await until(() => evaluate(configure + '?.textContent === "设置主访问密码"'), 'remote plugin password setup');
    await evaluate(configure + '.click()');
    assert.equal(await focused('#setting-auth-token'), true);
    await evaluate(`Array.from(document.querySelectorAll('#settings-panel-access button'))
      .find(button => button.textContent === '复制当前访问密码').click()`);
    await until(() => evaluate('window.copiedFixturePassword === "fixture-admin-password"'), 'local password copy');
    await escape('#b-settings', '!document.querySelector(".settings-dialog[open]")');
  } finally {
    await evaluate('window.fetch=manageFetch; DeckLabUI.copyText=manageCopy; delete window.copiedFixturePassword');
  }
  await until(() => evaluate('!document.querySelector(".settings-dialog")'), 'closed settings view has been removed');

  await evaluate(`(() => {
    const original = window.fetch;
    const fixture = window.pluginFixture = {original, submissions:[], fail:true, plugins:[
      {id:'esphome-board-driver', label:'ESPHome 串口板控', state:'available', manifest:'', error:''},
      {id:'modbus-driver', label:'Modbus 继电器', state:'available', manifest:'', error:''},
    ]};
    window.fetch = async function (url, options) {
      if (url !== '/api/plugins/board-control') return original(url, options);
      if (options?.method !== 'POST') {
        const snapshot = Response.json({available:true, plugins:fixture.plugins});
        if (!fixture.holdRead) return snapshot;
        fixture.holdRead = false;
        return new Promise(resolve => { fixture.releaseRead = () => resolve(snapshot); });
      }
      const body = JSON.parse(options.body);
      fixture.submissions.push(body);
      const plugin = fixture.plugins.find(item => item.id === body.id);
      if (Object.keys(body).length !== 1 || !plugin) return Response.json({error:'unexpected plugin request'}, {status:400});
      if (fixture.fail && body.id === 'modbus-driver') {
        Object.assign(plugin, {state:'failed', error:'测试插件包下载失败'});
        return Response.json({...plugin, state:'installing', phase:'preparing'}, {status:202});
      }
      return new Promise(resolve => { fixture.accept = () => {
        Object.assign(plugin, {state:'installing', phase:'downloading', error:''});
        resolve(Response.json(plugin, {status:202}));
      }; });
    };
  })()`);
  try {
    await evaluate(selector('#b-settings') + '.click()');
    await until(() => evaluate('!!document.querySelector(".settings-dialog[open] #settings-tab-plugins")'), 'open settings to install a plugin');
    await evaluate(selector('#settings-tab-plugins') + '.click()');
    const esphome = selector('[data-plugin="esphome-board-driver"]');
    const modbus = selector('[data-plugin="modbus-driver"]');
    const status = row => row + '?.querySelector("[role=status]")?.textContent';
    await until(() => evaluate(status(esphome) + '==="未安装"'), 'plugin initially not installed');
    await evaluate('pluginFixture.holdRead=true; ' + selector('#settings-panel-plugins .board-plugin-heading button') + '.click()');
    await until(() => evaluate('!!pluginFixture.releaseRead'), 'a catalog read is pending');
    await evaluate(esphome + '.querySelector("button").click()');
    await until(() => evaluate(status(esphome) + '==="正在提交安装请求…" && !!pluginFixture.accept'), 'plugin submit status');
    assert.deepEqual(await evaluate('pluginFixture.submissions'), [{id:'esphome-board-driver'}]);
    await evaluate('pluginFixture.accept()');
    await until(() => evaluate(status(esphome) + '==="下载并校验插件包…"'), 'plugin download phase');
    await evaluate('pluginFixture.releaseRead(); new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
    assert.equal(await evaluate(status(esphome)), '下载并校验插件包…');
    await evaluate('Object.assign(pluginFixture.plugins[0], {state:"installed",phase:"",manifest:"/var/lib/decklab/fixture/manifest.json"}); void 0');
    await until(() => evaluate(status(esphome) + '==="已安装"'), 'plugin completion appears by polling');
    assert.equal(await evaluate(esphome + '.querySelector("details").open'), false);
    await evaluate(esphome + '.querySelector("summary").click()');
    assert.equal(await evaluate(esphome + '.querySelector("input").value'), '/var/lib/decklab/fixture/manifest.json');
    await evaluate(modbus + '.querySelector("button").click()');
    await until(() => evaluate(status(modbus) + '==="安装失败"'), 'plugin failure appears on its own row');
    assert.equal(await evaluate(modbus + '.querySelector("[role=alert]").textContent'), '测试插件包下载失败');
    assert.equal(await evaluate(modbus + '.querySelector("button").textContent'), '重新安装');
    assert.equal(await evaluate(status(esphome)), '已安装');
    await escape('#b-settings', '!document.querySelector(".settings-dialog[open]")');
  } finally {
    await evaluate('window.fetch=pluginFixture.original; delete window.pluginFixture');
  }
};
