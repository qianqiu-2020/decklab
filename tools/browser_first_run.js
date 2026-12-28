'use strict';
// A temporary Web process handles setup and login. All devices below are simulated.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function firstRun({address, rpc, evaluate, wait, errors}) {
  const size = (width, height) => rpc('Emulation.setDeviceMetricsOverride',
    {width, height, deviceScaleFactor:1, mobile:width < 600});
  const screenshot = async (name, selector = 'main') => {
    await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
    assert.equal(await evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return !!el && el.scrollWidth <= el.clientWidth + 1 && document.documentElement.scrollWidth <= innerWidth + 1;
    })()`), true, name + ' overflow');
    assert.doesNotMatch(await evaluate('document.body.innerText'), /Cannot read properties|TypeError|undefined|null\b/);
    if (!process.env.DECKLAB_BROWSER_ARTIFACTS) return;
    const dir = process.env.DECKLAB_BROWSER_ARTIFACTS;
    fs.mkdirSync(dir, {recursive:true});
    fs.writeFileSync(path.join(dir, name + '.png'), Buffer.from((await rpc('Page.captureScreenshot')).data, 'base64'));
  };
  const language = lang => rpc('Network.setExtraHTTPHeaders', {headers:{'Accept-Language':lang}});
  // A native launcher opens an unrelated tab, without a script opener. Keep
  // the original tab (and any in-progress setup/terminal state) untouched.
  async function reopen(paths) {
    const original = (await rpc('Target.getTargetInfo')).targetInfo.targetId;
    const opened = await Promise.all(paths.map(path => rpc('Target.createTarget', {url:address + path})));
    const ids = new Set(opened.map(target => target.targetId));
    for (let tick = 0; tick < 60; tick++) {
      const {targetInfos} = await rpc('Target.getTargets');
      assert.ok(targetInfos.some(target => target.targetId === original));
      if (!targetInfos.some(target => ids.has(target.targetId))) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    throw new Error('Desktop launch left duplicate tabs open for ' + paths.join(', '));
  }
  // A matching condition also distinguishes the new document from the old
  // page when the 303 redirect races with Runtime.evaluate.
  async function loaded(expression) {
    for (let tick = 0; tick < 120; tick++) {
      try { if (await evaluate(expression)) return; }
      catch (error) { if (!/context|navigat/i.test(error.message)) throw error; }
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    throw new Error('Did not reach ' + expression + ' on ' + await evaluate('location.pathname'));
  }
  await rpc('Network.enable');
  await language('zh-CN');
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`
    window.demoPorts = [];
    window.inputRequests = 0;
    window.topologyReads = 0;
    const serialOnly = location.hash === '#serial-only';
    const send = window.fetch;
    window.fetch = function(url, options) {
      const route = new URL(url, location.origin).pathname;
      if (serialOnly && route === '/api/access') return send.call(window, url, options).then(async response =>
        response.ok ? Response.json({...await response.json(), usb_topology_enabled:true,
          flashing_enabled:window.demoFlash === true, collector_capabilities_pending:window.demoFlash === 'pending'}) : response);
      if (route === '/api/usb-topology') {
        window.topologyReads++;
        const children = window.directUSB ? [{
          path:'1-1', product:'USB accessory', speed_mbps:480, device_number:7, drivers:[], children:[], bindings:[],
        }] : [];
        return Promise.resolve(Response.json({available:true, platform:'darwin', buses:[{bus:1, children}],
          recorded:[], physical:[]}));
      }
      if (route === '/api/devices') return Promise.resolve(Response.json({
        devices:window.demoPorts, usb_serial_warnings:window.demoWarnings
      }, {status:window.demoOffline ? 503 : 200}));
      if (route === '/api/flash-discover') return Promise.resolve(Response.json({available:true, targets:[]}));
      if (route === '/api/image-library') return Promise.resolve(Response.json({artifacts:[], tasks:[]}));
      if (route === '/api/task-start' || route === '/api/session-send') window.inputRequests++;
      return send.call(window, url, options);
    };
  `});
  await size(1280, 816);
  await rpc('Page.navigate', {url:address + '/'});
  await loaded('document.documentElement?.lang === "zh-CN" && !!document.querySelector("#rules") && !!window.demoPorts');
  await screenshot('first-setup-zh');
  await evaluate('document.querySelector("#password").value = "draft"');
  await reopen(['/setup#decklab-open', '/#decklab-open']);
  assert.equal(await evaluate('document.querySelector("#password").value === "draft"'), true);
  await language('en-US');
  await size(390, 844);
  await rpc('Emulation.setEmulatedMedia', {features:[{name:'prefers-color-scheme',value:'dark'}]});
  await rpc('Page.navigate', {url:address + '/setup'});
  await loaded('document.documentElement?.lang === "en" && !!document.querySelector("#confirm")');
  await screenshot('first-setup-en-390');
  // Only synthetic strings. Do not send invalid candidates to the server or
  // expose any filled field in a screenshot, trace or assertion message.
  await evaluate(`window.tryValues = (value, again) => {
    const one = document.getElementById('password'), two = document.getElementById('confirm');
    one.value = value; two.value = again;
    two.dispatchEvent(new Event('input', {bubbles:true}));
    return [one, two].map(input => input.getAttribute('aria-invalid'));
  }`);
  for (const value of ['"x".repeat(11)', '" ".repeat(15)', '"🌳".repeat(11)', '"a".repeat(257)', '"a".repeat(13)+"\\t"']) {
    assert.deepEqual(await evaluate('tryValues(' + value + ',' + value + ')'), ['true','false']);
  }
  assert.deepEqual(await evaluate('tryValues("🌳".repeat(256), "🌳".repeat(256))'), ['false','false']);
  assert.deepEqual(await evaluate('tryValues("x".repeat(15), "y".repeat(15))'), ['false','true']);
  await evaluate('document.querySelector("form").requestSubmit()');
  assert.equal(await evaluate('document.activeElement.id'), 'confirm');
  await evaluate('document.querySelector("#reveal").click()');
  assert.equal(await evaluate('document.querySelectorAll("input[type=text]").length'), 2);
  await evaluate('window.dispatchEvent(new Event("blur"))');
  assert.equal(await evaluate('document.querySelectorAll("input[type=password]").length'), 2);
  await language('zh-CN');
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await size(1280, 816);
  await evaluate(`(() => {
    const value = crypto.randomUUID();
    document.getElementById("password").value = document.getElementById("confirm").value = value;
    document.querySelector("form").requestSubmit();
  })()`);
  await loaded('location.search === "?setup=workstation" && !!document.querySelector(".wiring-onboarding[open] .first-local")');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await wait('document.querySelector(".first-board").innerText.includes("未检测到")');
  // Older stations omit the capability. Do not infer it from flashing.
  assert.equal(await evaluate('!!document.querySelector("#b-first-usb-topology")'), false);
  await screenshot('first-serial-empty', '.wiring-body');
  await reopen(['/#decklab-open', '/#decklab-open']);
  assert.equal(await evaluate('!!document.querySelector(".wiring-onboarding[open] .first-local")'), true);
  const trial = 'document.querySelector(".first-demo")';
  assert.equal(await evaluate(trial + '?.open'), false);
  await size(320, 640);
  await evaluate(trial + '.querySelector("summary").click()');
  const demoCommands = 'Array.from(document.querySelectorAll(".first-demo code"), n => n.textContent)';
  const expectedCommands = [
    'decklab-demo --port 0',
    '"$HOME/Applications/DeckLab Station/decklab" demo --port 0',
    '.\\decklab.exe demo --port 0'
  ];
  assert.deepEqual(await evaluate(demoCommands), expectedCommands);
  await screenshot('first-demo-zh-320', '.first-demo');
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait(trial + '.innerText.includes("demo-k3") && !/[\\u4e00-\\u9fff]/.test(' + trial + '.innerText)');
  assert.deepEqual(await evaluate(demoCommands), expectedCommands);
  await screenshot('first-demo-en-320', '.first-demo');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await size(1280, 816);
  await wait('!!document.querySelector("#b-first-usb-flash:enabled")');
  await size(390, 844);
  const flash = 'document.querySelector("#b-first-usb-flash")';
  await screenshot('first-usb-only-390', '.wiring-body');
  await evaluate(flash + '.click()');
  await wait('!location.search && !document.querySelector(".wiring-dialog[open]") && !!document.querySelector("#flash-dialog[open] #fl-device")');
  assert.equal(await evaluate('window.inputRequests'), 0);
  await wait('document.querySelector("#fl-device").getBoundingClientRect().height > 0');
  assert.ok(await evaluate(`(() => {
    const device = document.querySelector('#fl-device').getBoundingClientRect();
    const image = document.querySelector('#fl-image-section').getBoundingClientRect();
    const footer = document.querySelector('#fl-confirm-options').getBoundingClientRect();
    return device.top >= 0 && device.bottom < innerHeight && (!image.height || device.bottom <= image.top)
      && (!footer.height || device.bottom <= footer.top) && document.querySelector('#fl-bound-boards').hidden;
  })()`), 'the USB-only entry shows the device selector above the fold');
  await screenshot('first-usb-select-390', '#fl-connect');
  await evaluate('document.querySelector("#fl-close").click()');
  await wait('!document.querySelector("#flash-dialog[open]")');
  await size(1280, 816);
  await evaluate('document.querySelector("#b-first-board").click()');
  await wait('!!document.querySelector("#b-first-usb-flash:enabled")');
  // Linux can detect an adapter even before a driver creates a serial device.
  await evaluate('window.demoWarnings = [{chip:"CH340",port:"1-2",brltty_rule:true},{chip:"FTDI FT232",port:"1-3"}]');
  await wait('document.querySelector(".first-adapters")?.innerText.includes("FTDI FT232")');
  assert.equal(await evaluate('!!' + trial), false);
  const guide = 'document.querySelector(".first-board").innerText';
  assert.match(await evaluate(guide), /CH340 · USB 1-2[\s\S]*brltty[\s\S]*FTDI FT232 · USB 1-3/);
  assert.doesNotMatch(await evaluate(guide), /未检测到日志串口|打开串口/);
  assert.equal(await evaluate('document.querySelectorAll(".first-adapters .first-port-id")[1].innerText.includes("brltty")'), false);
  await screenshot('first-serial-drivers', '.wiring-body');
  await evaluate(`window.demoPorts = [
    {key:"fixture",state:"pending",alive:false,dev:"/dev/ttyUSB8",connection_id:"failed",fail_count:1},
    {key:"history",state:"offline",last_dev:"/dev/ttyUSB9",fail_count:2}
  ]`);
  await wait('document.querySelector(".first-ports")?.innerText.includes("串口打开失败")');
  assert.match(await evaluate(guide), /ttyUSB8[\s\S]*自动重试/);
  assert.doesNotMatch(await evaluate(guide), /ttyUSB9|先看日志|打开串口/);
  assert.equal(await evaluate('document.querySelectorAll(".first-ports button").length'), 0);
  await size(360, 740);
  await screenshot('first-serial-failure-zh-360', '.wiring-body');
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector(".first-adapters").innerText.includes("No serial driver")');
  assert.doesNotMatch(await evaluate(guide), /[\u4e00-\u9fff]/);
  await screenshot('first-serial-failure-en-360', '.wiring-body');
  await evaluate('window.demoOffline = true');
  await wait('!document.querySelector(".first-adapters, .first-ports, #b-first-usb-flash")');
  await size(1280, 816);
  await evaluate(`DeckLabI18n.setLocale("zh-CN");
  window.demoOffline = false;
  window.demoWarnings = [];
  window.demoPorts = [
    {key:"fixture", state:"pending", alive:true, dev:"COM8", connection_id:"mock-1", capture_started:100, last_rx:107},
    {key:"blocked", alive:false, dev:"COM9", fail_count:2, serial_conflict:{kind:"access_denied"}},
    {key:"history", state:"offline", dev:"COM2"},
    {key:"ctrl", alive:true, dev:"COM1", controller:{provider:"mock"}}
  ]`);
  await wait('!!document.querySelector(".first-board .first-ports button")');
  assert.match(await evaluate(guide), /串口访问被拒绝/);
  assert.doesNotMatch(await evaluate(guide), /串口打开失败|FTDI FT232|CH340/);
  assert.equal(await evaluate('document.querySelectorAll(".first-ports li").length'), 2);
  assert.equal(await evaluate('document.querySelectorAll(".first-ports button").length'), 1);
  await screenshot('first-serial-zh', '.wiring-body');
  await size(390, 844);
  await screenshot('first-serial-zh-390', '.wiring-body');
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector(".first-board").innerText.includes("Open serial")');
  assert.doesNotMatch(await evaluate('document.querySelector(".first-board").innerText'), /[\u4e00-\u9fff]/);
  await screenshot('first-serial-en-390', '.wiring-body');
  // Reconnects and changes to an existing board's identity do not mean
  // another adapter was added. The user decides which port to open.
  assert.equal(await evaluate('document.querySelector(".first-port-new")'), null);
  await evaluate(`window.demoPorts[0].connection_id = "mock-2";
    window.demoPorts.push({key:"new",state:"pending",alive:true,dev:"COM18",connection_id:"mock-3"})`);
  await wait('document.querySelector(".first-port-new")?.textContent === "New port"');
  assert.equal(await evaluate('document.querySelectorAll(".first-port-new").length'), 1);
  await evaluate('document.querySelector(".first-only-new input").click()');
  const visiblePorts = 'Array.from(document.querySelectorAll(".first-ports li")).filter(n => n.offsetHeight).map(n => n.querySelector("strong").textContent)';
  assert.deepEqual(await evaluate(visiblePorts), ['COM18']);
  assert.equal(await evaluate('document.querySelector(".first-ports li[data-new] button").getAttribute("aria-label")'), 'Open serial COM18');
  await screenshot('first-serial-new-en-390', '.wiring-body');
  await size(320, 568);
  await evaluate(`DeckLabI18n.setLocale("zh-CN");
    window.demoPorts.push({key:"added",state:"pending",alive:true,dev:"COM19",connection_id:"mock-4"})`);
  await wait('document.querySelectorAll(".first-port-new").length === 2');
  assert.deepEqual(await evaluate(visiblePorts), ['COM18', 'COM19']);
  await screenshot('first-serial-new-zh-320', '.wiring-body');
  await evaluate('window.demoPorts = window.demoPorts.slice(0, 4)');
  await wait('!document.querySelector(".first-only-new")');
  assert.deepEqual(await evaluate(visiblePorts), ['COM8', 'COM9']);
  assert.equal(await evaluate('window.inputRequests'), 0);
  await evaluate('DeckLabI18n.setLocale("en")');
  // A real scroll must reveal both entry points after dismissing setup.
  // scrollIntoView() would also move an overflow:hidden container.
  await evaluate(`window.demoPorts = window.demoPorts.slice(0, 1);
    document.querySelector(".wiring-onboarding .agent-share-head button").click()`);
  await wait('!location.search && !document.querySelector(".wiring-dialog") && document.querySelectorAll("#grid .dev").length === 1');
  for (const [width, height] of [[320,568],[568,320]]) {
    await size(width, height);
    await rpc('Input.dispatchMouseEvent', {type:'mouseWheel', x:width/2, y:height-45, deltaX:0, deltaY:600});
    await wait(`["#b-first-board","#grid .dev"].every(selector => {
      const el = document.querySelector(selector);
      const {x,y,width,height} = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(x + width/2, y + height/2));
    })`);
    await screenshot('first-serial-directory-en-' + width, '#device-pane');
  }
  await evaluate('document.querySelector("#b-first-board").click()');
  await wait('!!document.querySelector(".first-ports button")');
  await size(390, 844);
  await evaluate('document.querySelector(".first-ports button").click()');
  await wait('!document.querySelector(".wiring-dialog[open]") && !location.search && !!document.querySelector("#detail .xterm")');
  assert.equal(await evaluate('window.inputRequests'), 0);
  // A serial-only station can still explain why no adapter has appeared.
  await rpc('Page.navigate', {url:address + '/?setup=workstation#serial-only'});
  await loaded('!!document.querySelector("#b-first-usb-topology:enabled")');
  assert.equal(await evaluate('!!document.querySelector("#b-first-usb-flash")'), false);
  assert.equal(await evaluate('window.topologyReads'), 0);
  await screenshot('first-usb-topology-390', '.wiring-body');
  await evaluate('document.querySelector("#b-first-usb-topology").click()');
  await wait('!location.search && !document.querySelector(".wiring-dialog[open]") && !!document.querySelector("#usb-topology-dialog[open]")');
  await wait('document.querySelector("#usb-topology-linux-view").textContent.includes("macOS")');
  assert.equal(await evaluate('window.topologyReads'), 1);
  assert.equal(await evaluate('window.inputRequests'), 0);
  assert.match(await evaluate('document.querySelector("#usb-topology-status").textContent'), /未列出 USB 设备|macOS lists no USB devices/);
  await evaluate(`document.querySelector("#usb-topology-linux-view").click();
    window.directUSB = true;
    document.querySelector("#usb-topology-refresh").click()`);
  await wait('document.querySelector("#usb-topology-tree").textContent.includes("USB accessory")');
  await screenshot('serial-only-accessory-390', '#usb-topology-dialog');
  const flashHint = '/刷机|flash the board/.test(document.querySelector("#usb-topology-status").textContent)';
  assert.equal(await evaluate(flashHint), false);
  // Capability changes must update the open dialog without probing USB again.
  for (const value of [true, 'pending', true, false]) {
    await evaluate(`window.demoFlash = ${JSON.stringify(value)}; document.dispatchEvent(new Event("visibilitychange"))`);
    await wait(`(${flashHint}) === ${value === true}`);
  }
  assert.equal(await evaluate('window.topologyReads'), 2);
  await evaluate('document.querySelector("#usb-topology-close").click()');
  await evaluate(`window.demoPorts = [{key:"fixture",state:"pending",alive:true,dev:"COM8",connection_id:"new"}];
    document.querySelector("#b-first-board").click()`);
  assert.equal(await evaluate('!!document.querySelector(".wiring-onboarding[open]")'), true);
  await wait('!!document.querySelector(".wiring-onboarding[open] .first-ports button:enabled")');
  assert.equal(await evaluate('document.querySelector(".first-ports strong").textContent'), 'COM8');
  assert.equal(await evaluate('!!document.querySelector("#b-first-usb-topology")'), false);
  assert.equal(await evaluate('window.topologyReads'), 2);
  assert.equal(await evaluate('window.inputRequests'), 0);
  await rpc('Network.clearBrowserCookies');
  await rpc('Page.navigate', {url:address + '/'});
  await loaded('location.pathname === "/login" && !!document.querySelector("details")');
  await evaluate('document.querySelector("details").open = true');
  await screenshot('first-login-help-390');
  await reopen(['/#decklab-open']);
  assert.equal(await evaluate('document.querySelector("details").open'), true);
  assert.deepEqual(errors, []);
  console.log('First run passed: isolated setup, USB topology, USB-only entry, validation, simulated port changes, console and login help.');
};
