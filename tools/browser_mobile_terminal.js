'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function mobileTerminal({evaluate, rpc, out, delay}) {
  async function size(width, height, mobile = true, deviceScaleFactor = 1) {
    await rpc('Emulation.setDeviceMetricsOverride', {width, height, mobile, deviceScaleFactor});
    await delay(300);
  }
  async function screenshot(name) {
    const {data} = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, 'terminal-' + name + '.png'), Buffer.from(data, 'base64'));
  }
  async function until(expression) {
    for (let i = 0; i < 80; i++) {
      if (await evaluate(expression)) return;
      await delay(50);
    }
    assert.fail('Timed out waiting for ' + expression);
  }
  async function click(id) {
    const target = await evaluate('document.getElementById(' + JSON.stringify(id) + ').getBoundingClientRect().toJSON()');
    assert.ok(target.width > 0 && target.height > 0, 'missing mobile control ' + id);
    const point = {x:target.x + target.width/2, y:target.y + target.height/2};
    await rpc('Input.dispatchTouchEvent', {type:'touchStart', touchPoints:[point]});
    await delay(65);
    await rpc('Input.dispatchTouchEvent', {type:'touchEnd', touchPoints:[]});
    await delay(100);
  }
  async function swipe(dx, dy) {
    const rect = await evaluate('document.getElementById("d-term").getBoundingClientRect().toJSON()');
    const x = rect.left + rect.width * .75, y = rect.top + rect.height * (dy > 0 ? .18 : .82);
    for (let i=0; i<=6; ++i) {
      await rpc('Input.dispatchTouchEvent', {type:i ? 'touchMove' : 'touchStart',
        touchPoints:[{x:x + dx*i/6, y:y + dy*i/6}]});
      await delay(28);
    }
    await rpc('Input.dispatchTouchEvent', {type:'touchEnd', touchPoints:[]});
    await delay(180);
  }
  await rpc('Emulation.setTouchEmulationEnabled', {enabled:true, maxTouchPoints:2});
  await size(390, 715, true, 2);
  // A collaborator name and an operator role are visible alongside the station actions.
  await evaluate('window.Terminal = class extends Terminal {constructor(...args) {super(...args); window.testTerm = this;}}');
  await evaluate('document.querySelector("[data-key=milkv2]").click()');
  await until('window.testTerm?.rows === 50');
  await until('document.querySelector("#share-status .collaboration-access")?.textContent.includes("操作者")');
  const log = [
    '[  0.001] Booting Linux on hart 0',
    '[  0.051] Machine model: K3 Pico-ITX',
    '[  0.083] Memory: 8762 MB available',
    '[  0.183] Initializing USB controller',
    '[  0.205] USB bus registered',
    '[  0.389] mmc0: new SDXC card',
    '[  0.452] EXT4-fs: mounted rootfs',
    '[  0.958] Run /sbin/init as init process',
    '[  OK  ] Started System Logging.',
    '[  OK  ] Started Network Manager.',
    '[  OK  ] Reached target Network.',
    '[  OK  ] Started OpenSSH server.',
    '[  OK  ] Started Serial Getty.',
    '',
    'Bianbu 4.0.10  ttyS0',
    '',
    'root@k3:~# uname -r',
    '6.18.3-generic',
    'root@k3:~# lsblk -o NAME,SIZE,TYPE',
    'NAME          SIZE TYPE',
    'nvme0n1     465.8G disk',
    '├─nvme0n1p1   256M part',
    '├─nvme0n1p2   256M part',
    '└─nvme0n1p3 465.3G part',
    'root@k3:~# echo 设备已就绪',
    '设备已就绪', 'root@k3:~# '
  ];
  const write = text => evaluate('new Promise(resolve => testTerm.write(' + JSON.stringify(text) + ',resolve))');
  await write('\r\n\r\n' + log.join('\r\n'));
  const atBottom = 'document.getElementById("d-term").scrollTop + document.getElementById("d-term").clientHeight >= document.getElementById("d-term").scrollHeight - 2';
  await delay(250);
  async function check(name) {
    const result = await evaluate('(()=>{const t=testTerm,host=document.querySelector("#d-term");return {' +
      'rows:t.rows,cols:t.cols,font:t.options.fontSize,width:document.scrollingElement.scrollWidth,' +
      'visible:host.clientHeight,screen:innerHeight,pannable:host.scrollWidth>host.clientWidth,' +
      'inside:document.getElementById("b-send").getBoundingClientRect().bottom<=innerHeight+1}})()');
    await until(atBottom);
    assert.ok(await evaluate(`(() => {
      const host = document.getElementById("d-term");
      const screen = host.querySelector(".xterm-screen").getBoundingClientRect();
      const y = screen.top + (testTerm.buffer.active.cursorY + 1) * screen.height / testTerm.rows;
      return y <= host.getBoundingClientRect().top + host.clientTop + host.clientHeight - 4;
    })()`), name + ' cursor above scrollbar');
    assert.ok(await evaluate('document.querySelector(".terminal-tools").clientHeight <= 48'), name + ' requires a single toolbar row');
    await screenshot(name);
    assert.ok(await evaluate(atBottom), name + ' must reveal latest output');
    console.log(name, result.cols, result.rows, result.font, result.visible);
    assert.equal(result.cols, 80);
    assert.equal(result.rows, 50);
    assert.ok(result.font >= 13, name + ' fixed grid must remain legible');
    assert.ok(result.visible >= result.screen * .48, name + ' keeps room for the terminal');
    assert.ok(result.inside);
    assert.ok(result.width <= await evaluate('innerWidth') + 1);
    if (result.width < 500) assert.ok(result.pannable, 'long lines must remain accessible');
  }
  await check('portrait');
  await click('d-in');
  // Emulate a WebView that only shrinks visualViewport when showing its IME.
  await evaluate('Object.defineProperty(visualViewport,"height",{configurable:true,value:375});visualViewport.dispatchEvent(new Event("resize"))');
  await until('document.getElementById("b-send").getBoundingClientRect().bottom <= 375');
  await until(atBottom);
  await screenshot('keyboard');
  await evaluate('delete visualViewport.height;visualViewport.dispatchEvent(new Event("resize"));document.activeElement.blur()');
  await until('document.getElementById("b-send").getBoundingClientRect().bottom > 680');
  await click('b-compact-station');
  await until('document.getElementById("decklab-version").clientWidth > 0');
  await screenshot('station');
  await click('b-compact-board');
  await until('document.getElementById("d-key").clientWidth > 0 && !document.getElementById("decklab-version").clientWidth');
  await screenshot('actions');
  await click('b-device-pane');
  await until('document.getElementById("device-pane").clientWidth > 0');
  await click('b-device-pane');
  await until('!document.getElementById("device-pane").clientWidth');
  assert.equal(await evaluate('localStorage.getItem("decklab-pane-collapsed")'), null);
  await click('b-compact-input');
  await until('document.getElementById("b-ctrlc").clientWidth > 0');
  await screenshot('input');
  await click('b-compact-input');
  await size(360, 658, true, 2);
  await check('narrow');
  await click('b-compact-search');
  await until('document.activeElement.id === "terminal-search"');
  // A search in a narrow embedded browser still needs visible results
  // above a tall keyboard, not just the search controls.
  await evaluate('Object.defineProperty(visualViewport,"height",{configurable:true,value:264});visualViewport.dispatchEvent(new Event("resize"))');
  await evaluate('document.activeElement.value="root";document.activeElement.dispatchEvent(new Event("input",{bubbles:true}))');
  await delay(250);
  await screenshot('search-keyboard');
  const visible = await evaluate('document.getElementById("d-term").clientHeight');
  assert.ok(visible >= 80, 'keyboard and search must leave at least five rows, got ' + visible);
  await evaluate('delete visualViewport.height;visualViewport.dispatchEvent(new Event("resize"))');
  await evaluate('document.activeElement.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true}))');
  await until('!document.getElementById("terminal-search").clientWidth');
  await size(340, 620);
  await check('small');
  await evaluate('DeckLabI18n.setLocale("en")');
  await rpc('Emulation.setEmulatedMedia', {features:[{name:'prefers-color-scheme', value:'dark'}]});
  await size(320, 568);
  await check('english');
  await until('document.querySelector("#share-status .collaboration-access")?.textContent.includes("Operator")');
  assert.ok(await evaluate('document.querySelector("#share-status .collaboration-access").textContent.includes("日志分享")'));
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await rpc('Emulation.setEmulatedMedia', {features:[{name:'prefers-color-scheme', value:'light'}]});
  await size(840, 370);
  await check('landscape');
  await click('b-compact-board');
  await until('document.getElementById("b-compact-station").clientWidth > 0');
  await click('b-compact-board');
  await size(390, 715);
  await swipe(0, 180);
  const paused = await evaluate('document.getElementById("d-term").scrollTop');
  assert.ok(paused > 0 && !await evaluate(atBottom), 'a finger drag pans upward within the live screen');
  await write('\r\nlive output while paused');
  await delay(140);
  assert.equal(await evaluate('document.getElementById("d-term").scrollTop'), paused);
  await swipe(0, 265);
  await until('testTerm.buffer.active.viewportY < testTerm.buffer.active.baseY');
  await swipe(-180, 0);
  await until('document.getElementById("d-term").scrollLeft > 80');
  await swipe(0, -260);
  await swipe(0, -260);
  await until(atBottom);
  await write('\r\n' + ' '.repeat(58) + 'RIGHT_EDGE');
  await evaluate('document.getElementById("d-term").scrollLeft = 0');
  // Allow Chromium to finish the native horizontal fling before tapping.
  await delay(500);
  await click('b-compact-search');
  await until('document.activeElement.id === "terminal-search"');
  await evaluate('document.activeElement.value="RIGHT_EDGE";document.activeElement.dispatchEvent(new Event("input",{bubbles:true}))');
  await click('terminal-search-current');
  await until('testTerm.getSelection() === "RIGHT_EDGE" && document.getElementById("d-term").scrollLeft > 120');
  await delay(200);
  await screenshot('search');
  const match = await evaluate(`(() => {
    const host = document.getElementById('d-term');
    const screen = host.querySelector('.xterm-screen').getBoundingClientRect();
    const bounds = host.getBoundingClientRect();
    const {start,end} = testTerm.getSelectionPosition();
    return {
      right:screen.left + end.x * screen.width/testTerm.cols, max:bounds.right,
      bottom:screen.top + (start.y + 1 - testTerm.buffer.active.viewportY) * screen.height/testTerm.rows,
      visible:bounds.bottom, top:bounds.top,
    };
  })()`);
  assert.ok(match.right < match.max && match.bottom <= match.visible && match.bottom > match.top,
    'search must reveal the entire match ' + JSON.stringify(match));
  await click('b-compact-search');
  await evaluate('document.dispatchEvent(new KeyboardEvent("keydown",{key:"f",ctrlKey:true,bubbles:true}))');
  await until('document.activeElement.id === "terminal-search"');
  await evaluate('document.activeElement.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true}))');
  await until('!document.getElementById("terminal-search").clientWidth');
  // Panning a tall alternate screen must not emit arrow keys or scroll
  // the normal buffer in the background.
  await write('\x1b[?1049h\x1b[2J\x1b[1;1Hfirst row\x1b[50;1Hlast row');
  await until('testTerm.buffer.active.type === "alternate"');
  await evaluate('document.getElementById("d-term").scrollTop = 0');
  await delay(130);
  await swipe(0, -190);
  await until('document.getElementById("d-term").scrollTop > 80');
  await write('\x1b[?1049l');
  await until('testTerm.buffer.active.type === "normal"');
  await click('b-compact-input');
  await click('b-device-pane');
  await until('document.getElementById("device-pane").clientWidth > 0');
  await evaluate('document.querySelector("[data-key=milkv]").click()');
  await until('!document.getElementById("device-pane").clientWidth && document.getElementById("b-compact-input").getAttribute("aria-expanded") === "false"');
  await size(1366, 768, false);
  await until('!document.getElementById("b-compact-board").clientWidth && document.getElementById("device-pane").clientWidth > 0');
  assert.equal(await evaluate('document.getElementById("d-term").classList.contains("terminal-fixed-zoom")'), false);
};
