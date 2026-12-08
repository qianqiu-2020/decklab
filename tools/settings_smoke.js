'use strict';
// Real settings UI and private collector, empty discovery and fixture metadata.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const net = require('node:net');
const {spawn} = require('node:child_process');
const {launchBrowser, stopBrowser} = require('./browser_launch');
const root = path.resolve(__dirname, '..');
const temporary = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-settings-ui-'));
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
let control, collector, chrome, ws;
(async () => {
  const reservation = net.createServer();
  await new Promise(resolve => reservation.listen(0, '127.0.0.1', resolve));
  const port = reservation.address().port;
  await new Promise(resolve => reservation.close(resolve));
  fs.mkdirSync(path.join(temporary,'empty-ports'));
  const seed = require('node:child_process').spawnSync('python3',['-c',"from decklab_core.storage import Store; import sys; s=Store(sys.argv[1]); s.bind({'serial':'FIXTURE-A','hostname':'fixture-a'},'fixture-physical-port','/fake/tty'); s.rename_attachment('fixture-port','fixture-left'); s.set_probe_settings('fixture-port',{'mode':'manual','command':''}); s.close()",path.join(temporary,'registry.sqlite3')],{cwd:root});
  assert.equal(seed.status,0,seed.stderr.toString());
  const hostEnvironment = {...process.env, DECKLAB_BASE:temporary, DECKLAB_MCP_ENABLED:'0', DECKLAB_AUTH_TOKEN:'', DECKLAB_BY_PATH:path.join(temporary,'empty-ports')};
  collector = spawn('python3',['-m','decklab_core.collector_server'],{cwd:root,env:hostEnvironment,stdio:['ignore','ignore','ignore']});
  control = spawn('python3', ['-m', 'decklab_core.control_server', String(port)], {cwd:root,
    env:hostEnvironment, stdio:['ignore','ignore','pipe']});
  let diagnostics = ''; control.stderr.on('data', chunk => {diagnostics = (diagnostics + chunk).slice(-4096);});
  const address = 'http://127.0.0.1:' + port;
  for (let n = 0; n < 100; n++) {
    if (control.exitCode != null) throw new Error(diagnostics);
    try {if ((await fetch(address + '/healthz')).ok) break;} catch (_) {}
    await delay(50);
  }
  const launched = await launchBrowser(path.join(temporary, 'chrome'));
  chrome = launched.chrome;
  const tab = await (await fetch('http://127.0.0.1:' + launched.port + '/json/new?' + encodeURIComponent(address), {method:'PUT'})).json();
  ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve,reject) => {ws.onopen = resolve; ws.onerror = reject;});
  let sequence = 0; const pending = new Map(), errors = [];
  ws.onmessage = event => {
    const message = JSON.parse(event.data);
    if (message.id) {const call = pending.get(message.id); pending.delete(message.id); message.error ? call.reject(message.error) : call.resolve(message.result);}
    else if (message.method === 'Runtime.consoleAPICalled') console.log('page:',message.params.args.map(a=>a.value).join(' '));
    else if (message.method === 'Page.javascriptDialogOpening') console.log('dialog:',message.params.message);
    else if (message.method === 'Runtime.exceptionThrown') errors.push(message.params.exceptionDetails.text);
  };
  const rpc = (method, params = {}) => new Promise((resolve,reject) => {const id = ++sequence; const timer=setTimeout(()=>{pending.delete(id);reject(new Error('CDP timeout: '+method+' '+String(params.expression||'').slice(0,100)));},8000);pending.set(id,{resolve:value=>{clearTimeout(timer);resolve(value);},reject:error=>{clearTimeout(timer);reject(error);}}); ws.send(JSON.stringify({id,method,params}));});
  const evaluate = async expression => {const result = await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true}); if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails)); return result.result.value;};
  const wait = async expression => {for (let n = 0; n < 100; n++) {if (await evaluate(expression)) return; await delay(50);} throw new Error('UI condition timed out: ' + expression + ' status=' + await evaluate('document.querySelector(".settings-dialog .settings-status")?.textContent'));};
  console.log('Settings browser: connected');
  await rpc('Runtime.enable'); await rpc('Page.enable');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1360,height:1000,deviceScaleFactor:1,mobile:false});
  await wait('!!document.querySelector("#workbench-actions #b-settings")');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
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
  const selectedSettingsTab = 'document.querySelector(".settings-dialog[open] .settings-nav [role=tab][aria-selected=true]").id';
  assert.equal(await evaluate(selectedSettingsTab), 'settings-tab-access');
  assert.equal(await evaluate('document.activeElement.id'), 'settings-tab-access');
  assert.equal(await evaluate('document.querySelector("#settings-panel-advanced").hidden'), true);
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".settings-footer button")).find(b=>b.textContent==="重启并应用").hidden'), true);
  await click('#settings-tab-flash');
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
  await enter('#setting-baud', '9600');
  await wait('document.querySelector(".settings-save-state").textContent === "有未保存的配置"');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-save-state").textContent === "已保存，待重启"');
  assert.deepEqual(JSON.parse(fs.readFileSync(path.join(temporary, 'web-settings.json'))),
    {version:1,environment:{BAUD:'9600'},documents:{}}, 'a single edit must not pin other defaults');
  const share = await (await fetch(address + '/api/settings', {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'export',include_secrets:false})})).json();
  assert.deepEqual(share.configuration.environment.SSH_PASSWORD,{$redacted:true});
  await click('#settings-tab-transfer');
  await evaluate(`(() => {const pack={format:'decklab-settings',version:1,configuration:{version:1,environment:{BAUD:'19200',TRANSFER_MAX_TOTAL_BYTES:'9007199254740993'}},browser:{language:'zh-CN',deviceOrder:{version:1,ids:['board:fixture-a','board:fixture-b']}},preferences:{version:1,boards:{'FIXTURE-A':{label:'fixture-imported'}},ports:{'fixture-port':{label:'fixture-imported-left'}}}};const file=new File([JSON.stringify(pack)],'preferences.json',{type:'application/json'});const transfer=new DataTransfer();transfer.items.add(file);const input=document.querySelector('.settings-dialog input[type=file]');input.files=transfer.files;input.dispatchEvent(new Event('change'));})()`);
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("已载入配置，尚未保存")');
  assert.equal(JSON.parse(fs.readFileSync(path.join(temporary, 'web-settings.json'))).environment.BAUD,'9600','import must not save automatically');
  assert.equal((await (await fetch(address+'/api/device-preferences')).json()).configuration.boards['FIXTURE-A'].label,'fixture-a','import must not apply registry preferences automatically');
  assert.equal(await sizeValue('#setting-transfer-max-total-bytes'), '9007199254740993 B');
  await enter(sizeInput, '1.5 GiB');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("将保存：波特率")');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("配置已保存")');
  assert.equal(await evaluate('JSON.parse(localStorage.getItem("decklab.device-order.v1")).ids[0]'),'board:fixture-a');
  assert.equal(JSON.parse(fs.readFileSync(path.join(temporary, 'web-settings.json'))).environment.BAUD,'19200');
  const savedSizes = JSON.parse(fs.readFileSync(path.join(temporary, 'web-settings.json'))).environment;
  assert.equal(savedSizes.TRANSFER_MAX_FILE_BYTES, '1610612736');
  assert.equal(savedSizes.TRANSFER_MAX_TOTAL_BYTES, '9007199254740993');
  assert.equal(await sizeValue(sizeInput), '1.5 GiB');
  await click('#settings-tab-devices');
  await evaluate('DeckLabI18n.setLocale("en")');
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
  await evaluate(`document.querySelector('.settings-login-defaults').closest('details').open = true`);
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
  await click('#settings-tab-access');
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector("#settings-tab-access").textContent === "Access & sharing"');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  const output = path.join(root,'dist/settings-ui'); fs.mkdirSync(output,{recursive:true});
  for (const [name,width,height] of [['desktop',1360,1000],['mobile',390,844]]) {
    await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:width<600});
    const dimensions = await evaluate(`(() => {const dialog=document.querySelector('.settings-dialog');return {width:dialog.getBoundingClientRect().width,scroll:dialog.scrollWidth,client:dialog.clientWidth}})()`);
    assert.ok(dimensions.width <= width && dimensions.scroll <= dimensions.client + 1, JSON.stringify(dimensions));
    const shot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,name+'.png'),Buffer.from(shot.data,'base64'));
  }
  const savedConfig = await (await fetch(address+'/api/settings')).json();
  assert.notEqual(savedConfig.active_revision,savedConfig.revision);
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

  await click('.settings-header button');
  await wait('!document.querySelector(".settings-dialog")');
  await evaluate(`(() => {
    const original = window.fetch.bind(window);
    const seen = window.fixtureSettingsRequests = [];
    let baud = '115200', revision = 'backend-v1';
    window.fetch = async (url, init) => {
      if (url === '/api/settings' && !init) {
        const reply = await original(url, init);
        return Response.json({...await reply.json(), remote_backend:true});
      }
      if (url !== '/api/settings?target=backend') return original(url, init);
      if (init?.body) {
        const body = JSON.parse(init.body);
        seen.push({url, body});
        if (body.action === 'preview') return Response.json({changes:['BAUD']});
        baud = body.configuration.environment.BAUD;
        revision = 'backend-v2';
        return Response.json({revision});
      }
      return Response.json({configuration:{version:1, environment:{BAUD:baud}, documents:{}},
        fields:[{name:'BAUD'}], document_names:[], revision, active_revision:'backend-v1'});
    };
  })()`);
  await click('#b-settings');
  await wait('document.querySelector(".settings-header select")?.value === "web"');
  await enter('#setting-public-origin', 'https://unsaved.example.test');
  await evaluate(`(() => {const node=document.querySelector('.settings-header select');const confirm=window.confirm;
    try {window.confirm=()=>false;node.value='backend';node.dispatchEvent(new Event('change'));}
    finally {window.confirm=confirm;} })()`);
  assert.equal(await evaluate('document.querySelector(".settings-header select")?.value'), 'web');
  assert.equal(await sizeValue('#setting-public-origin'), 'https://unsaved.example.test');
  await enter('#setting-public-origin', '');
  await evaluate(`(() => {const node=document.querySelector('.settings-header select');
    node.value='backend';node.dispatchEvent(new Event('change'));})()`);
  await wait('document.querySelector(".settings-header select")?.value === "backend"');
  assert.equal(await sizeValue('#setting-baud'), '115200');
  assert.equal(await evaluate('!!document.querySelector("#settings-tab-fleet")'), false);
  assert.equal(await evaluate('!!document.querySelector("#setting-public-origin")'), false);
  await enter('#setting-baud', '57600');
  await clickAction('查看改动');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("将保存：波特率")');
  await clickAction('保存配置');
  await wait('document.querySelector(".settings-dialog .settings-status").textContent.includes("配置已保存")');
  const clientId = await evaluate('DeckLabUI.clientId');
  assert.deepEqual(await evaluate('fixtureSettingsRequests'), ['preview', 'save'].map(action => ({
    url:'/api/settings?target=backend', body:{action, revision:'backend-v1', client_id:clientId,
      configuration:{version:1, environment:{BAUD:'57600'}, documents:{}}},
  })));
  assert.equal((await (await fetch(address + '/api/settings')).json()).configuration.environment.BAUD, '19200');
  assert.deepEqual(errors,[]);
  console.log('Settings browser checks passed: HTTPS validation, node scope, per-OS login masking, preview/save/import, personal order, desktop/mobile. The collector scans an empty directory and the remote node replies are fixtures.');
})().catch(error => {console.error(error);process.exitCode=1;}).finally(async () => {
  if (ws) ws.close();
  await stopBrowser(chrome);
  for (const child of [control,collector]) {if (child && child.exitCode == null) {child.kill('SIGTERM');await Promise.race([new Promise(resolve=>child.once('exit',resolve)),delay(2000)]);if(child.exitCode==null)child.kill('SIGKILL');}}
  await fs.promises.rm(temporary,{recursive:true,force:true,maxRetries:10,retryDelay:100});
});
