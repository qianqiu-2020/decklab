'use strict';
const assert = require('node:assert/strict');

module.exports = async function workbenchActions({evaluate, rpc, until}) {
  const selector = name => 'document.querySelector(' + JSON.stringify(name) + ')';
  const menuTrigger = '[popovertarget="platform-menu"]';
  const controls = ['#b-image-store', menuTrigger, '#b-shortcuts', '#b-settings', '#language-select',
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

  assert.deepEqual(await evaluate('Array.from(document.querySelector("#workbench-actions").children, n => n.id || n.getAttribute("popovertarget"))'),
    ['b-image-store', 'platform-menu', 'b-shortcuts', 'b-settings']);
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
};
