'use strict';
// Real settings UI and private collector, empty discovery and fixture metadata.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {startStationFixture} = require('./browser_station_fixture');
const {launchBrowser, stopBrowser} = require('./browser_launch');
const root = path.resolve(__dirname, '..');
const temporary = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-settings-ui-'));
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
let station, chrome, ws;
(async () => {
  const first = process.argv.includes('--first-run');
  const channels = process.argv.includes('--channels');
  const env = {DECKLAB_SETTINGS_BROWSER:'1'};
  if (channels) {
    const binary = path.join(temporary, process.platform === 'win32' ? 'channel-probe.exe' : 'channel-probe');
    require('node:child_process').execFileSync('go', ['build','-mod=readonly','-o',binary,'./examples/channel-probe'],
      {cwd:path.join(root, 'native', 'mcp-gateway')});
    fs.chmodSync(binary, 0o755);
    env.DECKLAB_SETTINGS_CHANNEL_PROBE = fs.realpathSync(binary);
  }
  station = first
    ? await startStationFixture('stationweb', 'TestFirstRunBrowser', {DECKLAB_FIRST_RUN_BROWSER:'1'})
    : await startStationFixture('stationweb', 'TestSettingsBrowser', env);
  const {address, base} = station.ready;
  assert.match(address, /^http:\/\/127\.0\.0\.1:\d+$/);
  const readSaved = () => JSON.parse(fs.readFileSync(path.join(base, 'web-settings.json')));
  const launched = await launchBrowser(path.join(temporary, 'chrome'));
  chrome = launched.chrome;
  const tab = await (await fetch('http://127.0.0.1:' + launched.port + '/json/new?' + encodeURIComponent(address), {method:'PUT'})).json();
  ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve,reject) => {ws.onopen = resolve; ws.onerror = reject;});
  const settingsRequests = [];
  let sequence = 0; const pending = new Map(), errors = [];
  ws.onmessage = event => {
    const message = JSON.parse(event.data);
    if (message.id) {const call = pending.get(message.id); pending.delete(message.id); message.error ? call.reject(message.error) : call.resolve(message.result);}
    else if (message.method === 'Network.requestWillBeSent') {
      const request = message.params.request;
      if (request.method === 'POST' && new URL(request.url).pathname === '/api/settings') {
        settingsRequests.push({url:request.url, body:JSON.parse(request.postData)});
      }
    }
    else if (message.method === 'Runtime.consoleAPICalled') console.log('page:',message.params.args.map(a=>a.value).join(' '));
    else if (message.method === 'Page.javascriptDialogOpening') console.log('dialog:',message.params.message);
    else if (message.method === 'Runtime.exceptionThrown') errors.push(message.params.exceptionDetails.text);
  };
  const rpc = (method, params = {}) => new Promise((resolve,reject) => {const id = ++sequence; const timer=setTimeout(()=>{pending.delete(id);reject(new Error('CDP timeout: '+method+' '+String(params.expression||'').slice(0,100)));},8000);pending.set(id,{resolve:value=>{clearTimeout(timer);resolve(value);},reject:error=>{clearTimeout(timer);reject(error);}}); ws.send(JSON.stringify({id,method,params}));});
  const evaluate = async expression => {const result = await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true}); if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails)); return result.result.value;};
  const wait = async expression => {for (let n = 0; n < 100; n++) {if (await evaluate(expression)) return; await delay(50);} throw new Error('UI condition timed out: ' + expression + ' status=' + await evaluate('document.querySelector(".settings-dialog .settings-status")?.textContent'));};
  console.log('Settings browser: connected');
  await rpc('Runtime.enable'); await rpc('Page.enable');
  if (first) return require('./browser_first_run')({address, rpc, evaluate, wait, errors});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1360,height:1000,deviceScaleFactor:1,mobile:false});
  await wait('!!document.querySelector("#workbench-actions #b-settings")');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  if (channels) {
    const dialog = 'document.querySelector("#extension-channels-dialog[open]")';
    const button = label => '[...(' + dialog + '?.querySelectorAll("button")||[])].find(el=>el.textContent===' +
      JSON.stringify(label) + '&&!el.matches(":disabled"))';
    const click = async label => {
      await wait('!!' + button(label));
      await evaluate(button(label) + '.click()');
    };
    const open = async () => {
      await wait('document.querySelector("#b-extension-channels")?.hidden === false');
      await evaluate('document.querySelector("#b-extension-channels").click()');
      await wait(dialog + '?.textContent.includes("JTAG")');
    };
    await open();
    await click('打开通路');
    await click('执行动作');
    await wait('/"calls"\\s*:\\s*1/.test(' + dialog + '?.textContent)');
    await rpc('Page.reload', {ignoreCache:true});
    await wait('!!document.querySelector("#workbench-actions #b-settings")');
    await open();
    await click('执行动作');
    await wait('/"calls"\\s*:\\s*2/.test(' + dialog + '?.textContent)');
    await click('续期');
    await click('关闭通路');
    await wait('!!' + button('打开通路'));
    assert.deepEqual(errors, []);
    console.log('Extension channel: real Web, collector, simulated probe, reload and close passed');
    return;
  }
  if (!process.argv.includes('--drivers')) {
    console.log('Settings browser: checking owner storage on the isolated collector');
    await evaluate('document.querySelector("#b-image-store").click()');
    await wait('!!document.querySelector("#is-storage")');
    await evaluate('document.querySelector("#is-storage").click()');
    await wait('!!document.querySelector("#storage-available")');
    assert.ok(await evaluate('document.querySelector("#image-storage-dialog").textContent.includes("64 GiB")'));
    assert.ok(await evaluate('document.querySelector("#storage-clear").disabled'));
    await evaluate('document.querySelector("#storage-close").click(); document.querySelector("#is-close").click()');
  }
  console.log('Settings browser: opening form');
  await evaluate('document.querySelector("#b-settings").click()');
  await wait('!!document.querySelector(".settings-dialog[open]")');
  console.log('Settings browser: checking form');
  const settingsSchema = await (await fetch(address + '/api/settings')).json();
  assert.deepEqual(await evaluate('[...document.querySelectorAll("[data-field]")].map(n=>n.dataset.field).sort()'),
    settingsSchema.fields.map(field=>field.name).filter(name => settingsSchema.k3_usb_speed_supported === true ||
      !['FLASH_K3_USB_SPEED','FLASH_USB2_PORTS'].includes(name)).sort());
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  const enter = (selector, value) => evaluate(`(() => {const input=document.querySelector(${JSON.stringify(selector)}); input.value=${JSON.stringify(value)}; input.dispatchEvent(new Event('input'));})()`);
  const clickAction = name => evaluate(`Array.from(document.querySelectorAll('.settings-dialog button')).find(b=>b.textContent===${JSON.stringify(name)}).click()`);
  if (process.argv.includes('--drivers')) {
    await require('./browser_serial_drivers')({rpc, evaluate, click, enter, wait, clickAction, readSaved, errors, root});
    return;
  }
  const selectedSettingsTab = 'document.querySelector(".settings-dialog[open] .settings-nav [role=tab][aria-selected=true]").id';
  assert.equal(await evaluate(selectedSettingsTab), 'settings-tab-access');
  assert.equal(await evaluate('document.activeElement.id'), 'settings-tab-access');
  assert.equal(await evaluate('document.querySelector("#settings-panel-advanced").hidden'), true);
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".settings-footer button")).find(b=>b.textContent==="重启并应用").hidden'), true);
  // WebKit clicks can leave focus on the previous tab. Check the first frame as well as keyboard navigation.
  const switched = await evaluate(`(() => {
    const from = document.querySelector('#settings-tab-access'), to = document.querySelector('#settings-tab-flash');
    const color = tab => getComputedStyle(tab).backgroundColor, selected = color(from), idle = color(to);
    to.click();
    return selected !== idle && color(from) === idle && color(to) === selected;
  })()`);
  assert.equal(switched, true, 'the highlight should move with the visible panel');
  assert.equal(await evaluate('document.activeElement.id'), 'settings-tab-flash');
  for (const type of ['keyDown','keyUp']) await rpc('Input.dispatchKeyEvent',{type,key:'ArrowRight',code:'ArrowRight'});
  assert.equal(await evaluate(selectedSettingsTab), 'settings-tab-storage');
  const flashTabPosition = await evaluate(`(() => {
    const rect = document.querySelector('#settings-tab-flash').getBoundingClientRect();
    return {x:rect.left+rect.width/2, y:rect.top+rect.height/2};
  })()`);
  for (const type of ['mousePressed','mouseReleased']) await rpc('Input.dispatchMouseEvent',{type,...flashTabPosition,button:'left',clickCount:1});
  assert.equal(await evaluate(selectedSettingsTab), 'settings-tab-flash');
  assert.equal(await evaluate('document.activeElement.id'), 'settings-tab-flash');
  assert.equal(settingsSchema.image_rapidgzip_supported, false);
  assert.equal(await evaluate('!!document.querySelector("#setting-image-rapidgzip")'), false);
  const importNote = 'document.querySelector("[data-field=IMAGE_RAPIDGZIP]").textContent';
  assert.match(await evaluate(importNote), /本地 .*镜像仍可正常导入.*pgzip/);
  const output = process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root,'build','settings-ui'); fs.mkdirSync(output,{recursive:true});
  const flashShot = await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(output,'flash-pgzip.png'),Buffer.from(flashShot.data,'base64'));
  const repository = 'document.querySelector("[data-field=IMAGE_INTERNAL_BROWSE]").closest(".settings-group").textContent';
  const originalRepository = await evaluate(repository);
  assert.match(originalRepository, /组织 Nexus 地址.*自定义下载地址（可选）/);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait(importNote + '.includes("You can still import local .tar.gz images using pgzip")');
  assert.match(await evaluate(repository), /Organization Nexus URL.*Nexus root URL.*self-signed certificates.*Custom download URL \(optional\).*custom browse path/);
  assert.doesNotMatch(await evaluate(repository), /[\u4e00-\u9fff]/);
  const englishFlash = await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(output,'flash-repository-en.png'),Buffer.from(englishFlash.data,'base64'));
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await wait(importNote + '.includes("本地")');
  assert.equal(await evaluate(repository), originalRepository);
  await clickAction('管理接线');
  await wait('!!document.querySelector(".wiring-dialog[open]")');
  assert.equal(await evaluate('document.querySelectorAll(".wiring-dialog[open]").length'), 1);
  assert.equal(await evaluate('!!window.DeckLabSettings || !!window.DeckLabControlSlots'), false);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector("#wiring-title")?.textContent === "Workstation wiring"');
  assert.match(await evaluate('document.querySelector(".wiring-dialog").textContent'), /Home Assistant URL/);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await evaluate('document.querySelector(".wiring-dialog").close()');
  await wait('!document.querySelector(".wiring-dialog")');
  await click('#settings-tab-access');
  await enter('#setting-public-origin', 'http://station.example.test');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").dataset.error === "true" && document.querySelector(".settings-dialog .settings-status").textContent.includes("HTTPS")');
  await enter('#setting-public-origin', 'https://station.example.test');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("将保存：工位对外地址")');
  await enter('#setting-public-origin', settingsSchema.configuration.environment.PUBLIC_ORIGIN);
  await evaluate(`(() => {const tab=document.querySelector('#settings-tab-access');tab.focus();
    tab.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true}));})()`);
  assert.equal(await evaluate('document.activeElement.id'), 'settings-tab-serial');
  assert.equal(await evaluate(selectedSettingsTab), 'settings-tab-serial');
  await click('#settings-tab-storage');
  const sizeInput = '#setting-transfer-max-file-bytes';
  const sizeValue = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').value');
  assert.equal(await sizeValue(sizeInput), '8 GiB');
  assert.equal(await sizeValue('#setting-transfer-max-total-bytes'), '32 GiB');
  assert.equal(await sizeValue('#setting-transfer-min-free-bytes'), '256 MiB');
  assert.equal(await sizeValue('#setting-scrollback'), '256 KiB');
  await enter(sizeInput, '8192 MiB');
  assert.equal(await evaluate('document.querySelector(".settings-save-state").textContent'), '配置已生效');
  await enter(sizeInput, '0.1 B');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("整数字节")');
  await enter(sizeInput, '8 GiB');
  await click('#settings-tab-serial');
  const excludedPorts = '#setting-serial-exclude-ports';
  assert.equal(await sizeValue(excludedPorts), '');
  await enter(excludedPorts, 'COM*');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("请填写完整串口名")');
  await enter(excludedPorts, '');
  assert.equal(await evaluate('document.querySelector("[data-field=PROBE_COMMAND]").hidden'), true);
  await enter('#setting-probe', 'custom');
  assert.equal(await evaluate('document.querySelector("[data-field=PROBE_COMMAND]").hidden'), false);
  assert.equal(await evaluate('document.querySelector("#setting-auto-configure-ssh").value'), '0');
  assert.equal(await evaluate('document.querySelector("#setting-auto-configure-ssh").disabled'), true);
  await enter('#setting-probe', 'linux');
  assert.equal(await evaluate('document.querySelector("#setting-auto-configure-ssh").value'), '1');
  await evaluate('document.querySelector("#setting-ssh-password").closest("details").open = true');
  assert.equal(await evaluate('document.querySelector("#setting-ssh-password").value'), '');
  await enter('#setting-ssh-password', 'temporary');
  await enter('#setting-ssh-password', '');
  await rpc('Network.enable', {maxPostDataSize:65536});
  await enter('#setting-baud', '9600');
  await wait('document.querySelector(".settings-save-state").textContent === "有未保存的配置"');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("将保存：波特率")');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-save-state").textContent === "已保存，待重启"');
  await rpc('Network.disable');
  assert.deepEqual(settingsRequests, ['preview', 'save'].map(action => ({
    url:address + '/api/settings', body:{action, revision:settingsSchema.revision,
      configuration:{version:1, environment:{BAUD:'9600'}, documents:{}}},
  })));
  assert.deepEqual(readSaved(),
    {version:1,environment:{BAUD:'9600'},documents:{}}, 'a single edit must not pin other defaults');
  const share = await (await fetch(address + '/api/settings', {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'export',include_secrets:false})})).json();
  assert.deepEqual(share.configuration.environment.SSH_PASSWORD,{$redacted:true});
  await click('#settings-tab-transfer');
  const importPack = async (pack, expected = '已载入配置，尚未保存') => {
    await evaluate(`(() => {
      const file = new File([JSON.stringify(${JSON.stringify(pack)})], 'preferences.json', {type:'application/json'});
      const transfer = new DataTransfer();
      transfer.items.add(file);
      const input = document.querySelector('.settings-dialog input[type=file]');
      input.files = transfer.files;
      input.dispatchEvent(new Event('change'));
    })()`);
    await wait(`document.querySelector(".settings-dialog .settings-status").textContent.includes(${JSON.stringify(expected)})`);
  };
  await importPack({format:'decklab-settings',version:1,configuration:{version:1,environment:{BAUD:'19200',IMAGE_RAPIDGZIP:'1',TRANSFER_MAX_TOTAL_BYTES:'9007199254740993'}},browser:{language:'zh-CN',deviceOrder:{version:1,ids:['board:fixture-a','board:fixture-b']}},preferences:{version:1,boards:{'FIXTURE-A':{label:'fixture-imported'}},ports:{'fixture-port':{label:'fixture-imported-left'}}}});
  assert.equal(readSaved().environment.BAUD,'9600','import must not save automatically');
  assert.equal((await (await fetch(address+'/api/device-preferences')).json()).configuration.boards['FIXTURE-A'].label,'fixture-a','import must not apply registry preferences automatically');
  assert.equal(await sizeValue('#setting-transfer-max-total-bytes'), '9007199254740993 B');
  await enter(sizeInput, '1.5 GiB');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("将保存：波特率")');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("配置已保存")');
  assert.equal(await evaluate('JSON.parse(localStorage.getItem("decklab.device-order.v1")).ids[0]'),'board:fixture-a');
  assert.equal(readSaved().environment.BAUD,'19200');
  const savedSizes = readSaved().environment;
  assert.equal(savedSizes.IMAGE_RAPIDGZIP, undefined, 'import must not change the hidden preference');
  assert.equal(savedSizes.TRANSFER_MAX_FILE_BYTES, '1610612736');
  assert.equal(savedSizes.TRANSFER_MAX_TOTAL_BYTES, '9007199254740993');
  assert.equal(await sizeValue(sizeInput), '1.5 GiB');
  await click('#settings-tab-devices');
  await enter('[data-board-label="FIXTURE-A"]', 'Modbus 继电器 1');
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.equal(await sizeValue('[data-board-label="FIXTURE-A"]'), 'Modbus 继电器 1');
  assert.match(await evaluate('document.querySelector("[data-board-label=FIXTURE-A]").closest("label").textContent'), /Device name/);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await enter('[data-board-label="FIXTURE-A"]', 'fixture-renamed');
  await evaluate('document.querySelector("[data-port-label=fixture-port]").closest("details").open=true');
  await enter('[data-port-label="fixture-port"]', 'fixture-right');
  await evaluate(`(() => {const select=document.querySelector('[data-port-probe="fixture-port"]');
    select.value='custom';select.dispatchEvent(new Event('change'));})()`);
  await enter('[data-port-command="fixture-port"]', 'echo fixture-only');
  await clickAction('预览设备偏好');
  await wait(`Array.from(document.querySelectorAll('.settings-body button')).some(b=>b.textContent==='保存设备偏好' && !b.disabled)`);
  await evaluate(`Array.from(document.querySelectorAll('.settings-body button')).find(b=>b.textContent==='保存设备偏好').click()`);
  await wait(`Array.from(document.querySelectorAll('.settings-body p')).some(p=>p.textContent.includes('设备偏好已保存并生效'))`);
  const preferences=await (await fetch(address+'/api/device-preferences')).json();
  assert.equal(preferences.configuration.boards['FIXTURE-A'].label,'fixture-renamed');
  assert.equal(preferences.configuration.ports['fixture-port'].label,'fixture-right');
  assert.equal(preferences.configuration.ports['fixture-port'].probe.command,'echo fixture-only');
  assert.deepEqual(Object.keys(preferences.configuration.boards),['FIXTURE-A'],'preferences cannot manufacture board identities');
  await click('#settings-tab-transfer');
  await evaluate(`(() => {const originalURL=URL.createObjectURL;URL.createObjectURL=function(blob){window.exportedSettingsBlob=blob;return originalURL.call(URL,blob)};const originalClick=HTMLAnchorElement.prototype.click;HTMLAnchorElement.prototype.click=function(){if(this.download==='decklab-settings.json')return;return originalClick.call(this)};document.querySelectorAll('#settings-panel-transfer input[type=checkbox]')[1].click();Array.from(document.querySelectorAll('#settings-panel-transfer button')).find(b=>b.textContent==='导出分享配置').click();})()`);
  await wait('!!window.exportedSettingsBlob');
  const exported = await evaluate('exportedSettingsBlob.text().then(text=>JSON.parse(text))');
  assert.equal(exported.preferences.boards['FIXTURE-A'].label,'fixture-renamed');
  assert.equal(exported.preferences.ports['fixture-port'].label,'fixture-right');
  assert.equal(exported.browser.deviceOrder.ids[0],'board:fixture-a');
  assert.deepEqual(exported.configuration.environment.SSH_PASSWORD,{$redacted:true});
  await click('#settings-tab-serial');
  await enter(excludedPorts, 'COM1,COM8');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("排除串口")');
  const serialShot = await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(output, 'settings-serial-exclusions.png'), Buffer.from(serialShot.data, 'base64'));
  assert.ok(await evaluate(`!!document.querySelector('.settings-os-login-heading').getClientRects().length`));
  await clickAction('添加系统登录配置');
  assert.equal(await evaluate('document.activeElement.dataset.login'), 'os');
  await enter('.settings-os-login [data-login=os]', 'ubuntu');
  await enter('.settings-os-login [data-login=ssh_user]', 'fixture');
  await enter('.settings-os-login [data-login=ssh_password]', 'fixture-password');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("配置已保存")');
  assert.deepEqual((await (await fetch(address + '/api/settings')).json()).configuration.documents.profiles.login_defaults,
    {ubuntu:{ssh_user:'fixture', ssh_password:{$redacted:true}}});
  assert.equal(await sizeValue('.settings-os-login [data-login=ssh_password]'), '');
  assert.match(await evaluate('document.querySelector(".settings-os-login [data-login=ssh_password]").placeholder'), /已设置/);
  for (const id of ['Bianbu', 'Debian']) {
    await clickAction('添加系统登录配置');
    const row = '.settings-os-login:last-child ';
    await enter(row + '[data-login=os]', id);
    await enter(row + '[data-login=console_user]', 'fixture');
    await enter(row + '[data-login=console_password]', 'fixture-' + id);
  }
  await clickAction('保存配置');
  await wait('document.querySelectorAll(".settings-os-login [data-login=os][readonly]").length === 3');
  const savedLogins = (await (await fetch(address + '/api/settings')).json()).configuration.documents.profiles.login_defaults;
  assert.deepEqual(savedLogins, {
    bianbu:{console_user:'fixture', console_password:{$redacted:true}},
    debian:{console_user:'fixture', console_password:{$redacted:true}},
    ubuntu:{ssh_user:'fixture', ssh_password:{$redacted:true}},
  });
  assert.ok(await evaluate(`[...document.querySelectorAll('.settings-os-login input[type=password]')].every(input => !input.value)`));
  await evaluate(`(() => {
    const row = [...document.querySelectorAll('.settings-os-login')].find(el => el.querySelector('[data-login=os]').value === 'bianbu');
    row.scrollIntoView({block:'center'});
  })()`);
  const loginShot = await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(output,'settings-login-defaults.png'), Buffer.from(loginShot.data,'base64'));
  await evaluate(`(() => {
    const row = [...document.querySelectorAll('.settings-os-login')].find(el => el.querySelector('[data-login=os]').value === 'bianbu');
    const input = row.querySelector('[data-login=console_password]');
    input.value = 'fixture-updated';
    input.dispatchEvent(new Event('input'));
  })()`);
  await clickAction('保存配置');
  await wait(`[...document.querySelectorAll('.settings-os-login input[type=password]')].every(input => !input.value)`);
  const updated = readSaved().documents.profiles.login_defaults;
  assert.equal(updated.bianbu.console_password, 'fixture-updated');
  assert.equal(updated.debian.console_password, 'fixture-Debian');
  assert.equal(updated.ubuntu.ssh_password, 'fixture-password');
  await click('#settings-tab-access');
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector("#settings-tab-access").textContent === "Access & sharing"');
  await wait('document.querySelector("#settings-tab-advanced").textContent === "Advanced"');
  await wait('document.querySelector(".settings-os-login-heading").textContent.includes("Add OS credentials")');
  await wait('document.querySelector("[data-field=SERIAL_EXCLUDE_PORTS]").textContent.includes("Excluded serial ports")');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  for (const [name,width,height] of [['desktop',1360,1000],['mobile',390,844]]) {
    await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:width<600});
    const dimensions = await evaluate(`(() => {const dialog=document.querySelector('.settings-dialog');return {width:dialog.getBoundingClientRect().width,scroll:dialog.scrollWidth,client:dialog.clientWidth}})()`);
    assert.ok(dimensions.width <= width && dimensions.scroll <= dimensions.client + 1, JSON.stringify(dimensions));
    const shot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,name+'.png'),Buffer.from(shot.data,'base64'));
  }
  const savedConfig = await (await fetch(address+'/api/settings')).json();
  assert.notEqual(savedConfig.active_revision,savedConfig.revision);
  const replyOnce = (path, status, response, action = '') => evaluate(`(() => {
    const original = window.fetch;
    window.fetch = async (...args) => {
      if (!String(args[0]).endsWith(${JSON.stringify(path)}) ||
          (args[1]?.method || 'GET') !== '${action ? "POST" : "GET"}') return original(...args);
      window.fetch = original;
      const request = JSON.parse(args[1]?.body || '{}');
      if ((request.action || '') !== ${JSON.stringify(action)}) throw new Error('Unexpected settings action');
      if (request.action === 'preview' && !request.configuration.documents.hardware) throw new Error('Expected hardware');
      return Response.json(${JSON.stringify(response)}, {status:${status}});
    };
  })()`);
  // An unavailable Mac Agent can block a service path change before the restart begins.
  const statusText = 'document.querySelector(".settings-dialog .settings-status").textContent';
  const idleError = '尚未确认设备助手和图形用例已空闲，请检查服务状态后重试';
  await replyOnce('/api/settings', 423, {error:idleError, blocker:'active-api'}, 'activate');
  await clickAction('重启并应用');
  await wait(statusText + ' === ' + JSON.stringify(idleError));
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.equal(await evaluate(statusText), 'Could not confirm that Device Assistant and graphical tests are idle. Check the services and try again.');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await clickAction('重启并应用');
  let applied;
  for (let n=0; n<100; n++) {
    try { applied=await (await fetch(address+'/api/settings',{signal:AbortSignal.timeout(1000)})).json(); }
    catch (_) { applied=null; }
    if (applied && applied.active_revision===savedConfig.revision) break;
    await delay(100);
  }
  assert.equal(applied && applied.active_revision,savedConfig.revision);
  assert.equal(applied.configuration.environment.BAUD,'19200');
  assert.equal(applied.configuration.environment.SERIAL_EXCLUDE_PORTS,'COM1,COM8');

  await click('.settings-header button');
  await wait('!document.querySelector(".settings-dialog")');
  await click('#b-settings');
  await wait('!!document.querySelector(".settings-dialog[open]")');
  assert.equal(await evaluate(`!!document.querySelector('.settings-header select, [data-field^="BACKEND_"], [data-field="MCP_PYTHON"]')`), false);
  assert.equal(await evaluate('!!document.querySelector("#settings-tab-fleet") && !!document.querySelector("#settings-tab-plugins")'), true);
  assert.equal(await sizeValue('#setting-baud'), '19200');
  assert.equal(await sizeValue(excludedPorts), 'COM1,COM8');
  await enter('#setting-public-origin', 'https://unsaved.example.test');
  await evaluate(`(() => {const confirm=window.confirm;
    try {window.confirm=()=>false; document.querySelector('.settings-header button').click();}
    finally {window.confirm=confirm;} })()`);
  assert.equal(await evaluate('!!document.querySelector(".settings-dialog[open]")'), true);
  assert.equal(await sizeValue('#setting-public-origin'), 'https://unsaved.example.test');
  await enter('#setting-public-origin', applied.configuration.environment.PUBLIC_ORIGIN);
  await click('.settings-header button');
  await wait('!document.querySelector(".settings-dialog")');
  assert.equal((await (await fetch(address + '/api/settings')).json()).configuration.environment.BAUD, '19200');
  // Simulate a missing driver and a bad .app path without installing or loading any driver.
  const missingDriver = '插件程序缺失或不可用，可尝试重新安装原版本。';
  const badPath = '外置板控驱动清单的 argv[0] 指向目录，请填写可执行文件的绝对路径。macOS 应用请选择 Contents/MacOS 中的程序。';
  const failure = {state:'failed', manifest:'', error:missingDriver};
  await replyOnce('/api/plugins/board-control', 200, {available:true, plugins:[
    {...failure, id:'esphome-board-driver', label:'ESPHome 串口板控', built_in:true},
    {...failure, id:'modbus-driver', label:'Modbus 继电器'}
  ]});
  await click('#b-settings');
  await wait('!!document.querySelector(".settings-dialog[open]")');
  await click('#settings-tab-plugins');
  await wait('!!document.querySelector(".board-plugin details summary")');
  await click('.board-plugin details summary');
  const alerts = '[...document.querySelectorAll(".board-plugin [role=alert]")].filter(n=>n.offsetWidth).map(n=>n.textContent)';
  assert.deepEqual(await evaluate(alerts), [missingDriver, missingDriver]);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector("#settings-tab-plugins").textContent === "Plugins"');
  const hint = 'The plugin executable is missing or unavailable. Try reinstalling the same version.';
  const pluginNames = '[...document.querySelectorAll(".board-plugin h4")].map(n=>n.textContent)';
  assert.deepEqual(await evaluate(alerts), [hint, hint]);
  assert.deepEqual(await evaluate(pluginNames), ['ESPHome serial board control', 'Modbus relay']);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  assert.deepEqual(await evaluate(pluginNames), ['ESPHome 串口板控', 'Modbus 继电器']);
  assert.deepEqual(await evaluate(alerts), [missingDriver, missingDriver]);
  await evaluate('DeckLabI18n.setLocale("en")');
  await click('#settings-tab-transfer');
  await replyOnce('/api/settings', 400, {error:badPath}, 'preview');
  const control = {provider:'external', manifest:'/example/驱动 清单.json', controller:'fixture', slot:2, actions:['reset']};
  await importPack({format:'decklab-settings',version:1,configuration:{version:1,documents:{hardware:{boards:{fixture:{control}}}}}}, 'Contents/MacOS');
  assert.match(await evaluate(statusText), /^In the external board control driver manifest, argv\[0\] points to a folder\..*inside Contents\/MacOS\.$/);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await wait('document.querySelector("#settings-tab-plugins").textContent === "插件"');
  assert.equal(await evaluate(statusText), badPath);
  await click('.settings-header button');
  await wait('!document.querySelector(".settings-dialog")');
  // Only the managed Mac keeps its own service paths when importing a draft.
  for (const host of ['mac-managed', 'mac-foreground', 'linux', 'windows']) {
    const managed = host === 'mac-managed', mac = host.startsWith('mac-');
    const windows = host === 'windows';
    await evaluate(`(() => {
      const original = window.fetch;
      window.fetch = async (...args) => {
        const response = await original(...args);
        if (response.url !== location.origin + '/api/settings') return response;
        window.fetch = original;
        const snapshot = await response.json();
        snapshot.image_rapidgzip_supported = ${mac ? false : windows ? undefined : true};
        delete snapshot.image_import_pipeline_supported;
        if (${managed}) snapshot.fields.find(f => f.name === 'BASE').read_only = true;
        if (${mac}) {
          snapshot.configuration.environment.IMAGE_RAPIDGZIP = '1';
          snapshot.fields.find(f => f.name === 'SOCKET').max_bytes = 103;
          for (const name of ['RESCUE_BIN', 'TRUST_LOOPBACK']) snapshot.fields.find(f => f.name === name).hidden = true;
        }
        if (${windows}) snapshot.configuration.environment.BY_PATH = 'Windows COM';
        return Response.json(snapshot);
      };
    })()`);
    await click('#b-settings');
    await wait('!!document.querySelector(".settings-dialog[open]")');
    assert.equal(await evaluate('document.querySelector("#setting-base").readOnly'), managed);
    assert.equal(await evaluate('document.querySelector("[data-field=SOCKET]").textContent.includes("103")'), mac);
    for (const name of ['RESCUE_BIN', 'TRUST_LOOPBACK']) {
      assert.equal(await evaluate(`!!document.querySelector('[data-field="${name}"]')`), !mac, host + ' ' + name);
    }
    const inactive = {RESCUE_BIN:'/example/other-helper', TRUST_LOOPBACK:'1', IMAGE_RAPIDGZIP:'0'};
    const imported = windows ? 'C:\\Example\\Preview' : '/example/preview';
    const original = await sizeValue('#setting-static');
    const status = 'document.querySelector(".settings-status").textContent';
    await click('#settings-tab-transfer');
    if (managed) {
      const paths = ['base', 'static', 'socket', 'handoff', 'by-path'];
      const hostPaths = () => Promise.all(paths.map(name => sizeValue('#setting-' + name)));
      const before = await hostPaths();
      settingsRequests.length = 0;
      await rpc('Network.enable', {maxPostDataSize:65536});
      await importPack({format:'decklab-settings',version:1,configuration:{version:1,environment:{
        BASE:'/example/imported',STATIC:imported,SOCKET:'/example/collector.sock',
        HANDOFF:'/example/handoff.json',BY_PATH:'/dev/serial/by-path',BAUD:'9600',...inactive
      }}});
      await rpc('Network.disable');
      assert.deepEqual(settingsRequests.map(r => r.body.action), ['preview']);
      assert.deepEqual(settingsRequests[0].body.configuration.environment, {BAUD:'9600'});
      assert.deepEqual(await hostPaths(), before);
      assert.equal(await sizeValue('#setting-baud'), '9600');
      assert.match(await evaluate(status), /已保留本机服务路径/);
      const screenshot = async language => {
        const shot = await rpc('Page.captureScreenshot',{format:'png'});
        fs.writeFileSync(path.join(output, 'settings-mac-import-' + language + '.png'), Buffer.from(shot.data, 'base64'));
      };
      await screenshot('zh');
      await evaluate('DeckLabI18n.setLocale("en")');
      await wait(status + '.includes("Kept this station’s service paths")');
      assert.deepEqual(await evaluate('[...document.querySelectorAll("#settings-panel-transfer h4")].map(h=>h.textContent)'), ['Import','Export']);
      await screenshot('en');
      await evaluate('DeckLabI18n.setLocale("zh-CN")');
      await enter('#setting-baud', '19200');
      for (const name of paths.slice(1)) {
        assert.equal(await evaluate(`document.querySelector("#setting-${name}").readOnly`), false);
      }
      await enter('#setting-static', imported);
    } else {
      // The fixture intentionally rejects path edits. Capture just this preview in the browser.
      await evaluate(`(() => {
        const original = window.fetch;
        window.fetch = async (...args) => {
          if (!String(args[0]).endsWith('/api/settings') || args[1]?.method !== 'POST') return original(...args);
          window.fetch = original;
          window.pathPreview = JSON.parse(args[1].body);
          return Response.json({changes:['STATIC']});
        };
      })()`);
      await importPack({format:'decklab-settings',version:1,configuration:{version:1,environment:{STATIC:imported,...inactive}}});
      assert.equal(await evaluate('window.pathPreview.action'), 'preview');
      assert.deepEqual(await evaluate('window.pathPreview.configuration.environment'), mac ? {STATIC:imported} : {STATIC:imported,...inactive});
      if (!mac) {
        await enter('#setting-rescue-bin', settingsSchema.configuration.environment.RESCUE_BIN);
        await enter('#setting-trust-loopback', settingsSchema.configuration.environment.TRUST_LOOPBACK);
      }
      assert.doesNotMatch(await evaluate(status), /已保留本机服务路径/);
    }
    assert.equal(await sizeValue('#setting-static'), imported, host);
    await enter('#setting-static', original);
    if (managed) {
      await importPack({format:'decklab-settings',version:1,configuration:{version:1,environment:{STATIC:original}}});
      assert.doesNotMatch(await evaluate(status), /已保留本机服务路径/);
    }
    await click('#settings-tab-flash');
    if (mac) {
      assert.equal(await evaluate('!!document.querySelector("#setting-image-rapidgzip")'), false);
    } else {
      assert.equal(await evaluate('document.querySelector("#setting-image-rapidgzip").value'), '0');
      assert.match(await evaluate('document.querySelector("[data-field=IMAGE_RAPIDGZIP]").textContent'), /3 GiB.*pgzip/);
      await enter('#setting-image-rapidgzip', '1');
      await wait('document.querySelector("#setting-image-rapidgzip").value === "1"');
      await enter('#setting-image-rapidgzip', '0');
    }
    await click('.settings-header button');
    await wait('!document.querySelector(".settings-dialog")');
    console.log('Settings draft paths checked for ' + host);
  }
  // Model a station with its own image source and the optional import capability.
  const source = {IMAGE_INTERNAL_BROWSE:'https://repo.example.test/browse/', IMAGE_INTERNAL_DOWNLOAD:'https://repo.example.test/firmware/'};
  await evaluate(`(async () => {
    const original = window.fetch, snapshot = await (await original('/api/settings')).json();
    Object.assign(snapshot.configuration.environment, ${JSON.stringify(source)});
    snapshot.image_rapidgzip_supported = false;
    snapshot.image_import_pipeline_supported = true;
    window.importActions = [];
    window.fetch = async (url, init) => {
      if (url !== '/api/settings') return original(url, init);
      if (!init?.body) return Response.json(snapshot);
      const {action, configuration:{environment}} = JSON.parse(init.body);
      window.importActions.push([action, environment]);
      if (action === 'preview' && environment.IMAGE_INTERNAL_DOWNLOAD && !environment.IMAGE_INTERNAL_DOWNLOAD.endsWith('/'))
        return Response.json({error:'内部镜像地址无效'}, {status:400});
      if (!['0','1'].includes(environment.IMAGE_RAPIDGZIP))
        return Response.json({error:'选项无效：IMAGE_RAPIDGZIP'}, {status:400});
      if (action === 'save') {
        Object.assign(snapshot.configuration.environment, environment);
        snapshot.revision = snapshot.active_revision = 'saved-import';
        return Response.json({revision:snapshot.revision});
      }
      return Response.json({changes:['IMAGE_RAPIDGZIP']});
    };
  })()`);
  await click('#b-settings');
  await wait('!!document.querySelector(".settings-dialog[open]")');
  await click('#settings-tab-flash');
  const acceleration = '#setting-image-rapidgzip';
  const captureAcceleration = async language => {
    assert.equal(await sizeValue('#setting-image-internal-browse'), source.IMAGE_INTERNAL_BROWSE);
    assert.equal(await sizeValue('#setting-image-internal-download'), source.IMAGE_INTERNAL_DOWNLOAD);
    if (language === 'en') assert.doesNotMatch(await evaluate(repository), /[\u4e00-\u9fff]/);
    else assert.equal(await evaluate(repository), originalRepository);
    await evaluate('document.querySelector("#setting-image-rapidgzip").scrollIntoView({block:"center"})');
    assert.equal(await evaluate('document.querySelector(".settings-body").scrollWidth <= document.querySelector(".settings-body").clientWidth + 1'), true);
    const shot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output, 'settings-import-pipeline-' + language + '.png'), Buffer.from(shot.data,'base64'));
  };
  assert.equal(await sizeValue(acceleration), '0');
  assert.match(await evaluate(importNote), /加速本地镜像导入.*默认.*本地 \.tar\.gz.*解压.*校验.*内存不足/);
  assert.doesNotMatch(await evaluate(importNote), /rapidgzip|刷机后/);
  await captureAcceleration('zh');
  const downloadField = '#setting-image-internal-download', invalidSource = 'https://repo.example.test/下载';
  const editState = '[document.activeElement.id, document.querySelector(".settings-body").scrollTop]';
  await evaluate(`document.querySelector("${downloadField}").focus()`);
  const editing = await evaluate(editState);
  assert.equal(editing[0], downloadField.slice(1));
  assert.ok(editing[1] > 0);
  await enter(downloadField, invalidSource);
  assert.deepEqual(await evaluate(editState), editing);
  await clickAction('查看改动');
  await wait(statusText + ' === "内部镜像地址无效"');
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.equal(await evaluate(statusText), 'Invalid organization image URL.');
  assert.equal(await sizeValue(downloadField), invalidSource);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await enter(downloadField, source.IMAGE_INTERNAL_DOWNLOAD);
  const imagePack = value => ({format:'decklab-settings', version:1,
    configuration:{version:1, environment:{IMAGE_RAPIDGZIP:value}}});
  await click('#settings-tab-transfer');
  await importPack(imagePack('yes'), '加速本地镜像导入');
  assert.match(await evaluate(statusText), /选项无效/);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait(statusText + '.includes("Speed up local image imports")');
  assert.match(await evaluate(statusText), /Invalid option/);
  assert.doesNotMatch(await evaluate(importNote), /rapidgzip|[\u4e00-\u9fff]/);
  assert.match(await evaluate(importNote), /Speed up local image imports.*Off \(default\).*On.*decompression.*memory/);
  assert.equal(await evaluate('DeckLabI18n.translate("已并行校验")'), 'Verified during decompression');
  await importPack(imagePack('1'), 'Settings imported as a draft');
  assert.match(await evaluate(statusText), /Controller changes: Speed up local image imports/);
  await click('#settings-tab-flash');
  assert.equal(await sizeValue(acceleration), '1');
  await captureAcceleration('en');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await clickAction('查看改动');
  await wait(statusText + '.includes("将保存：加速本地镜像导入")');
  await clickAction('保存配置');
  await wait(statusText + '.includes("配置已保存")');
  assert.equal(await sizeValue(acceleration), '1');
  assert.equal(await evaluate('document.querySelector(".settings-save-state").textContent'), '配置已生效');
  await enter(acceleration, '0');
  await clickAction('保存配置');
  await wait(statusText + '.includes("配置已保存")');
  assert.equal(await sizeValue(acceleration), '0');
  assert.deepEqual(await evaluate('window.importActions'), [
    ['preview',{IMAGE_INTERNAL_DOWNLOAD:invalidSource}],
    ['preview',{IMAGE_RAPIDGZIP:'yes'}], ['preview',{IMAGE_RAPIDGZIP:'1'}], ['preview',{IMAGE_RAPIDGZIP:'1'}],
    ['save',{IMAGE_RAPIDGZIP:'1'}], ['save',{IMAGE_RAPIDGZIP:'0'}],
  ]);
  await click('.settings-header button');
  console.log('Local import acceleration checked with simulated capability, option validation and live save.');
  assert.deepEqual(errors,[]);
  console.log('Settings browser checks passed: HTTPS validation, local preview/save/restart, per-OS login masking, import, personal order, desktop/mobile. Only an offline registry fixture was used.');
})().finally(async () => {
  try {
    if (ws) ws.close();
    await stopBrowser(chrome);
  } finally {
    try { if (station) await station.close(); }
    finally { await fs.promises.rm(temporary,{recursive:true,force:true,maxRetries:10,retryDelay:100}); }
  }
}).catch(error => {console.error(error);process.exitCode=1;});
