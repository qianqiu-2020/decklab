'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function terminalWorkspace({evaluate, rpc, out, posts}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const click = name => evaluate(id(name) + '.click()');
  const attr = (name, key) => evaluate(id(name) + '.getAttribute(' + JSON.stringify(key) + ')');
  async function wait(expression) {
    for (let i = 0; i < 90; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    assert.fail(expression);
  }
  async function key(name, modifiers = 0) {
    const keys = {f:70,Enter:13,Escape:27};
    const params = {key:name,code:name === 'f' ? 'KeyF' : name,modifiers,
      windowsVirtualKeyCode:keys[name],nativeVirtualKeyCode:keys[name]};
    const text = name === 'Enter' && !modifiers ? {text:'\r', unmodifiedText:'\r'} : {};
    await rpc('Input.dispatchKeyEvent',{...params,...text,type:'keyDown'});
    await rpc('Input.dispatchKeyEvent',{...params,type:'keyUp'});
  }
  async function checkToolsPosition(label) {
    await wait(id('terminal-tools-trigger') + '.getAttribute("aria-expanded") === "true"');
    const bounds = await evaluate(`(() => {
      const trigger = ${id('terminal-tools-trigger')};
      const menu = ${id('terminal-view-menu')};
      const button = trigger.getBoundingClientRect();
      const popup = menu.getBoundingClientRect();
      const viewport = window.visualViewport;
      return {
        open: menu.matches(':popover-open'), expanded: trigger.getAttribute('aria-expanded'),
        button: button.toJSON(), popup: popup.toJSON(),
        left: viewport.offsetLeft, right: viewport.offsetLeft + viewport.width,
        top: viewport.offsetTop, bottom: viewport.offsetTop + viewport.height
      };
    })()`);
    assert.ok(bounds.open, label + ' opens the toolbar menu');
    const {button, popup, left, right, top, bottom} = bounds;
    const wantedLeft = Math.max(left + 8, Math.min(button.right - popup.width, right - popup.width - 8));
    assert.ok(Math.abs(popup.left - wantedLeft) <= 2 && popup.right <= right - 7,
      label + ' anchors horizontally to the tool button: ' + JSON.stringify({button, popup, left, right}));
    assert.ok((Math.abs(popup.top - button.bottom - 4) <= 2 || Math.abs(button.top - popup.bottom - 4) <= 2) &&
      popup.top >= top + 7 && popup.bottom <= bottom - 7,
    label + ' stays next to the tool button and inside the visible viewport: ' + JSON.stringify({button, popup, top, bottom}));
    assert.equal(bounds.expanded, 'true');
  }
  async function checkFlashMenu(trigger, menu, expected) {
    await evaluate(id(trigger) + '.focus()');
    await key('Enter');
    await wait(id(menu) + '.matches(":popover-open")');
    assert.deepEqual(await evaluate(`Array.from(${id(menu)}.querySelectorAll('button'), button => button.id)`), expected);
    assert.equal(await attr(trigger, 'aria-controls'), menu);
    await key('Escape');
    await wait('!' + id(menu) + '.matches(":popover-open")');
    assert.equal(await evaluate('document.activeElement.id'), trigger);
  }

  assert.ok(await evaluate(id('b-usb-direct-flash') + '.checkVisibility()'), 'USB-only entry is visible without a serial selection');
  await checkFlashMenu('b-home-flash-menu', 'home-flash-menu', ['b-flash-discover', 'b-fast-flash', 'b-ram-boot']);
  // Simulate a live serial stream and record only the query scope of archive searches.
  await evaluate(`window.workspaceTerminals = [];
    const Original = window.Terminal;
    window.Terminal = class extends Original {
      constructor(...args) { super(...args); workspaceTerminals.push(this); }
    };
    window.workspaceSearches = [];
    const previous = window.fetch;
    window.fetch = function(url, ...rest) {
      const address = new URL(url, location.href);
      if (address.pathname === '/api/boot-search') {
        workspaceSearches.push(Object.fromEntries(address.searchParams));
        return Promise.resolve(new Response(JSON.stringify({results:[],more:false,total:0})));
      }
      return previous.call(this, url, ...rest);
    };
    document.querySelector('[data-key="milkv2"]').click();`);
  await wait(id('d-loading-status') + '.offsetWidth > 0');
  assert.match(await evaluate(id('d-loading-status') + '.textContent'), /正在读取终端/);
  await wait('workspaceTerminals[0]?.buffer.active.getLine(0)?.translateToString(true).includes("workspace-marker")');
  assert.equal(await evaluate(id('d-loading-status') + '.offsetWidth'), 0);
  assert.equal(await evaluate('workspaceTerminals.length'), 1, 'recover without replacing the terminal');
  await checkFlashMenu('b-device-flash-menu', 'flash-menu', ['b-flash', 'b-device-fast-flash', 'b-device-ram-boot', 'b-device-usb-flash']);
  await evaluate(id('b-device-menu') + '.focus()');
  await key('Enter');
  await wait(id('device-menu') + '.matches(":popover-open")');
  assert.ok(await evaluate(`['b-info','b-identify','b-probe-settings','b-rescue','b-device-diagnostics']
    .every(id => document.querySelectorAll('#device-menu #' + id).length === 1)`));
  await key('Escape');
  await wait('!' + id('device-menu') + '.matches(":popover-open")');
  assert.equal(await evaluate('document.activeElement.id'), 'b-device-menu');
  // Chromium dispatches the toggle event separately from closing the native popover.
  await wait(id('b-device-menu') + '.getAttribute("aria-expanded") === "false"');
  assert.equal(await evaluate(id('b-board-control') + '.closest(".board-operations") !== null'), true);
  assert.equal(await evaluate('document.querySelectorAll("[role=search] #terminal-search").length'),1);
  // The workbench shortcut bubbles from its controls. xterm owns terminal control keys.
  await evaluate('window.workspaceInput = document.getElementById("terminal-search"); document.getElementById("terminal-search-current").focus()');
  await key('f', 2);
  assert.ok(await evaluate('document.activeElement === workspaceInput'));
  await rpc('Input.insertText', {text:'workspace-marker'});
  assert.equal(await evaluate(`workspaceInput.dispatchEvent(new KeyboardEvent('keydown',
    {key:'Enter', isComposing:true, bubbles:true, cancelable:true}))`), true);
  assert.deepEqual(await evaluate(`[workspaceSearches.length, ${id('terminal-search-status')}.textContent]`), [0,'']);
  await key('Enter');
  await wait(id('terminal-search-status') + '.textContent === "1 / 2"');
  assert.ok(await evaluate('workspaceInput === document.activeElement && workspaceTerminals.length === 1'));
  await key('Enter', 8);
  await wait(id('terminal-search-status') + '.textContent === "2 / 2"');
  await click('terminal-search-next');
  assert.equal(await evaluate(id('terminal-search-status') + '.textContent'), '1 / 2');
  await click('terminal-search-prev');
  assert.equal(await evaluate(id('terminal-search-status') + '.textContent'), '2 / 2');
  await click('terminal-search-current');
  assert.equal(await evaluate(id('terminal-search-status') + '.textContent'), '1 / 2');
  assert.equal(await evaluate('workspaceSearches.length'),0);
  await evaluate('workspaceInput.focus()');
  await key('Enter', 2);
  await wait('workspaceSearches.length === 1');
  assert.deepEqual(await evaluate('[workspaceSearches[0].key,workspaceSearches[0].q,workspaceSearches[0].recent]'),
    ['milkv2','workspace-marker','1']);
  await click('b-records-close');
  await key('f', 2);
  assert.deepEqual(await evaluate('[document.activeElement === workspaceInput,workspaceInput.selectionStart,workspaceInput.selectionEnd]'),
    [true,0,'workspace-marker'.length]);
  await rpc('Input.insertText',{text:'not-on-this-screen'});
  await key('Enter');
  await wait('workspaceSearches.length === 2');
  assert.deepEqual(await evaluate('[workspaceSearches[1].q, !!workspaceSearches[1].recent, !!workspaceSearches[1].since, !!workspaceSearches[1].until]'),
    ['not-on-this-screen',false,false,false]);
  await click('b-records-close');
  await evaluate('workspaceInput.focus()'); await key('Escape');
  assert.deepEqual(await evaluate('[workspaceInput.value,document.getElementById("terminal-search-status").textContent,'+
    'document.activeElement === workspaceTerminals[0].textarea]'), ['','',true]);

  await click('b-device-pane');
  assert.equal(await attr('b-device-pane','aria-expanded'),'false');
  assert.equal(await attr('device-pane-icon','href'),'/static/icons.svg#i-layout-sidebar-left-expand');
  assert.equal(await evaluate('localStorage.getItem("decklab-pane-collapsed")'),'1');
  await click('b-info');
  assert.equal(await attr('b-info','aria-expanded'),'true');
  await click('b-expand');
  assert.equal(await attr('b-expand','aria-pressed'),'true');
  assert.equal(await attr('terminal-expand-icon','href'),'/static/icons.svg#i-arrows-minimize');
  assert.equal(await evaluate('document.getElementById("b-expand-label").textContent'),'还原');
  assert.deepEqual(await evaluate('[document.body.classList.contains("terminal-max"),workspaceTerminals.length,'+
    'workspaceInput === document.getElementById("terminal-search"),workspaceTerminals[0].element.isConnected]'),
    [true,1,true,true]);
  fs.writeFileSync(path.join(out,'ui-terminal-workspace.png'), Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await click('b-expand');
  assert.equal(await attr('b-expand','aria-pressed'),'false');
  await click('b-home');
  assert.equal(await evaluate('document.getElementById("detail").hidden'),true);
  await evaluate('document.querySelector(\'[data-key="musepi2"]\').click()');
  assert.equal(await attr('b-info','aria-expanded'),'false');
  assert.equal(await attr('b-device-pane','aria-expanded'),'false');
  await click('b-device-pane');
  assert.equal(await evaluate('localStorage.getItem("decklab-pane-collapsed")'),'0');
  await click('terminal-tools-trigger');
  await wait(id('terminal-view-menu') + '.matches(":popover-open")');
  await checkToolsPosition('Desktop');
  const toolbarTop = await evaluate(id('terminal-tools-trigger') + '.getBoundingClientRect().top');
  await click('b-expand');
  await wait('Math.abs(' + id('terminal-tools-trigger') + '.getBoundingClientRect().top - ' + toolbarTop + ') > 8');
  await evaluate('new Promise(requestAnimationFrame)');
  await checkToolsPosition('Expanded terminal shifts the toolbar');
  await click('b-expand');
  await evaluate(`window.displayFont = ${id('terminal-font-size')}; window.displayMenu = ${id('terminal-view-menu')};
    displayFont.focus(); displayFont.value = '20'; displayFont.dispatchEvent(new Event('change',{bubbles:true}));`);
  assert.deepEqual(await evaluate(`[displayFont === ${id('terminal-font-size')},
    document.activeElement === displayFont, localStorage.getItem('decklab-terminal-font-size'),
    ${id('d-archive')}.style.getPropertyValue('--terminal-font-size')]`), [true,true,'20','20px']);
  assert.equal(await evaluate('workspaceTerminals.at(-1).options.fontSize'),20);
  await click('b-serial-size');
  assert.match(await evaluate(id('d-size-status') + '.textContent'), /空闲 Linux shell/);
  await click('b-command-nav');
  assert.equal(await attr('b-command-nav','aria-expanded'),'true');
  assert.ok(await evaluate(`displayMenu === ${id('terminal-view-menu')} && displayMenu.matches(':popover-open')`));
  await checkToolsPosition('Record sidebar');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:540,deviceScaleFactor:1,mobile:true});
  await wait('innerWidth === 390');
  await evaluate('new Promise(requestAnimationFrame)');
  await checkToolsPosition('Narrow viewport');
  await rpc('Emulation.setPageScaleFactor',{pageScaleFactor:1.25});
  await wait('visualViewport.scale > 1');
  await evaluate('new Promise(requestAnimationFrame)');
  await checkToolsPosition('Zoomed viewport');
  await rpc('Emulation.setPageScaleFactor',{pageScaleFactor:1});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1500,height:1200,deviceScaleFactor:1,mobile:false});
  await click('b-command-nav');
  assert.equal(await attr('b-command-nav','aria-expanded'),'false');
  await click('terminal-tools-trigger');

  await evaluate(`window.workspaceStreams = [];
    window.EventSource = class {
      constructor() { workspaceStreams.push(this); }
      close() { this.closed = true; }
    };
    document.querySelector('[data-key="milkv2"]').click();`);
  await wait('workspaceStreams.length === 1 && !!document.querySelector("#d-tabs button[data-kind=ssh]")');
  await evaluate(`workspaceStreams[0].onmessage({data:JSON.stringify({sid:'serial',key:'milkv2',off:230,
    input_owner:{id:'fixture-owner',actor:'another-client',client_id:'other',generation:1}})})`);
  assert.deepEqual(await evaluate(`[${id('b-serial-size')}.hidden,${id('b-serial-size')}.disabled]`),[false,true]);
  await evaluate('document.querySelector("#d-tabs button[data-kind=ssh]").click()');
  await wait('workspaceStreams.length === 2 && !!document.querySelector("#d-tabs .on[data-kind=ssh]")');
  assert.ok(await evaluate('workspaceStreams[0].closed'));
  await evaluate(`workspaceStreams[0].onmessage({data:JSON.stringify({sid:'serial',key:'milkv2',off:256,input_owner:null})})`);
  assert.deepEqual(await evaluate(`[${id('b-serial-size')}.hidden,${id('b-serial-size')}.disabled,
    displayFont === ${id('terminal-font-size')}, displayFont.value]`),[true,true,true,'20']);
  await click('terminal-tools-trigger');
  await click('b-redraw');
  await wait('workspaceStreams.length === 3');
  assert.ok(await evaluate('workspaceStreams[1].closed'));
  await click('terminal-tools-trigger');
  await evaluate('document.querySelector("#d-tabs button[data-kind=adb]").click()');
  await wait('workspaceStreams.length === 4 && !!document.querySelector("#d-tabs .on[data-kind=adb]")');
  assert.deepEqual(await evaluate(`[${id('b-serial-size')}.hidden,${id('b-serial-size')}.disabled,
    ${id('terminal-font-size')}.value]`),[true,false,'20']);

  await click('b-records');
  const archiveSelector = JSON.stringify('#d-logs [data-entry="file:serial-20260921.log"]');
  await wait(`(() => {
    if (document.querySelector('#d-tabs .on[data-kind="log"]')) return true;
    document.querySelector(${archiveSelector})?.click();
    return false;
  })()`);
  await wait(id('d-archive') + '.checkVisibility() && ' + id('d-archive') + '.textContent.includes("workspace archive marker")');
  assert.deepEqual(await evaluate(`[${id('b-serial-size')}.hidden,${id('terminal-font-size')}.value,
    ${id('d-archive')}.style.getPropertyValue('--terminal-font-size')]`), [true,'20','20px']);
  await click('terminal-tools-trigger');
  await click('b-redraw');
  await wait(id('d-archive') + '.textContent.includes("workspace archive marker")');
  assert.equal(await evaluate('workspaceStreams.length'),4,'archive redraw does not open a terminal stream');

  await rpc('Page.reload');
  await wait(`document.querySelectorAll('#grid>.dev').length === 5 && ${id('terminal-font-size')}?.value === '20'`);
  assert.deepEqual(posts, [], 'local search and workspace navigation must not write input or geometry to a board');
};
