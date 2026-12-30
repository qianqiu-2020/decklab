'use strict';
const {readAsset} = require('../tests/browser_assets');
// Exercise the production wiring editor without connected hardware.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {launchBrowser, stopBrowser} = require('./browser_launch');
const source = readAsset('static/control-slots.js');
const origin = 'https://fixture.invalid';
const groups = ['North', 'South'];
const controllers = groups.map(id => ({id, origin, name:id, area:'Lab', credential_saved:true}));
const boards = [{serial:'A', label:'Alpha', uart:'COM7'}, {serial:'B', label:'Beta', uart:'COM9'},
  {serial:'C', label:'Replacement', uart:'COM7'}];
const bindings = new Map();
const saved = [];
const savedScopes = [];
const activated = [];
const usbOnly = process.argv.includes('--usb-serial-only');
const usbController = {key:'fixture-controller', connection_id:'fixture-usb-connection', label:'USB controller',
  port:'COM14', slots:[0,1,2,3], power_slots:[0]};
const usbBindings = new Map([['B', {serial:'B', controller_key:usbController.key, slot:3, allow_agent:false, fallback:false}]]);
const usbRequests = [];
let usbNetworkAvailable = false;
let fullController = false;
let handoff;
let delayedScan;
const server = http.createServer(async (req, res) => {
  if (req.url === '/vendor/preact/preact.umd.js') {
    res.setHeader('Content-Type','text/javascript; charset=utf-8');
    return res.end(fs.readFileSync(path.join(__dirname, '../vendor/preact/preact.umd.js')));
  }
  if (req.url === '/static/app.css') {
    res.setHeader('Content-Type','text/css; charset=utf-8');
    return res.end(fs.readFileSync(path.join(__dirname, '../static/app.css')));
  }
  if (req.url === '/static/tasks.js') {
    res.setHeader('Content-Type','text/javascript; charset=utf-8');
    return res.end(readAsset('static/tasks.js'));
  }
  if (req.url === '/static/control-slots.js') {
    res.setHeader('Content-Type','text/javascript; charset=utf-8');
    return res.end(source);
  }
  if (req.url.startsWith('/api/tasks?')) {
    res.setHeader('Content-Type','application/json');
    return res.end('{"tasks":[]}');
  }
  if (req.url !== '/api/control-slots') {
    res.setHeader('Content-Type','text/html; charset=utf-8');
    return res.end('<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">' +
      '<link rel="stylesheet" href="/static/app.css">' +
      '<script>window.DeckLabUI={fetch:async(...args)=>{const r=await window.fetch(...args);const json=r.json.bind(r);' +
      'r.json=async()=>{const data=await json();if(data.slots?.[0]?.key==="Late/9")setTimeout(()=>window.lateScanParsed=true,0);return data};return r}};' +
      'window.confirmCalls=0;window.confirm=()=>{window.confirmCalls++;return true}</script>' +
      '<script src="/vendor/preact/preact.umd.js"></script><script src="/static/tasks.js"></script>' +
      '<script src="/static/control-slots.js"></script><button onclick="DeckLabControlSlots.open()">Bulk</button>');
  }
  let body = '';
  for await (const chunk of req) body += chunk;
  const op = JSON.parse(body);
  if (usbOnly) {
    usbRequests.push(op);
    if (fullController) {
      res.setHeader('Content-Type','application/json');
      if (op.action === 'list') return res.end(JSON.stringify({revision:'v2', connections:[], controllers:[], bindings:[],
        serial_slot_control:true, serial_controllers:[usbController],
        boards:usbController.slots.map(slot=>({serial:'DEMO-BOARD-'+slot, uart:slot ? 'COM'+slot : ''})),
        serial_bindings:usbController.slots.map(slot=>({serial:'DEMO-BOARD-'+slot,
          controller_key:usbController.key, slot, controller_current:true, allow_agent:false}))}));
      if (op.action !== 'control-serial-slot') return res.writeHead(400).end('{"error":"unexpected action"}');
      return res.end(JSON.stringify({task:{id:'c'.repeat(24), kind:'hardware-'+op.command,
        targets:[{serial:op.expected_serial}], state:'completed', request_id:op.request_id, outcome:'acknowledged',
        result:{action:op.command, control_result:'acknowledged', control:{slot:op.slot, provider:'esphome-board',
          observation:'not-checked', transport:'serial', acknowledged:true}}}}));
    }
    if (op.action === 'save-serial') {
      const {serial, controller_key, slot, allow_agent} = op;
      usbBindings.set(serial, {serial, controller_key, slot, allow_agent});
    }
    if (op.action === 'remove-serial') usbBindings.delete(op.serial);
    if (op.action === 'number-serial') usbController.number = op.number;
    res.setHeader('Content-Type','application/json');
    return res.end(JSON.stringify(op.action === 'list' ? {revision:'v1', boards,
      connections:usbNetworkAvailable ? [origin] : [], controllers:[],
      bindings:usbNetworkAvailable ? [{origin, key:'North/0', serial:'A'}] : [],
      serial_controllers:[usbController], serial_bindings:[...usbBindings.values()],
    } : {ok:true, revision:'v1'}));
  }
  const slots = groups.flatMap(name => (name === 'North' ? [0,1,2,3] : [1,2,3,4]).map(number => ({
    key:name+'/'+number, name, area:'Lab', entities:{reset:'reset','enter-download':'download'}, present:true,
    timed_power:number === 0,
    serial:bindings.get(name+'/'+number)?.serial || '', allow_agent:!!bindings.get(name+'/'+number)?.allow_agent,
    occupied_online:name==='South' && number===1 && !!bindings.get('South/1')?.serial,
    suspended:handoff?.key===name+'/'+number
  })));
  let visible = slots.filter(slot => slot.name === op.controller);
  if (op.action === 'saved') visible = [{...slots[0], serial:'LEGACY', legacy:true, present:false}];
  if (op.action === 'discover' && op.origin === 'https://delayed.example.test') {
    await new Promise(resolve => { delayedScan = resolve; });
    visible = [{...slots[0], key:'Late/9', name:'Late'}];
  }
  const data = op.action==='list' ? {revision:'v1', connections:[origin], controllers, boards,
    bindings:[...bindings].filter(([,binding]) => binding.serial).map(([key,binding]) => ({origin,key,...binding})),
    handoff:op.serial ? handoff : undefined} : ['discover', 'saved'].includes(op.action) ? {
      slots:visible, controllers, origin:op.origin, scan:op.action === 'saved' ? 'saved-scan' : op.controller ? 'scan' : '',
    } : op.action==='identify-slot'
      ? {task:{id:'fixture-identify',state:'completed',result:{serial:'NEW-BOARD'}}} : {ok:true};
  if (op.action==='identify-slot') activated.push(op);
  if (op.action==='save') {
    saved.push(op.changes);
    savedScopes.push(op.scan);
    for (const [key, value] of Object.entries(op.changes)) bindings.set(key, value);
  }
  res.setHeader('Content-Type','application/json'); res.end(JSON.stringify(data));
});
async function test() {
  const profile = fs.mkdtempSync(path.join(os.tmpdir(),'decklab-wiring-'));
  let chrome, ws;
  try {
    await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
    const launched = await launchBrowser(profile);
    chrome = launched.chrome;
    const url = 'http://127.0.0.1:'+server.address().port;
    const tab = await (await fetch('http://127.0.0.1:'+launched.port+'/json/new?'+url,{method:'PUT'})).json();
    ws = new WebSocket(tab.webSocketDebuggerUrl);
    await new Promise((resolve,reject)=>{ws.onopen=resolve; ws.onerror=reject;});
    let id = 0;
    const pending = new Map();
    ws.onmessage = event => {
      const msg = JSON.parse(event.data);
      if (pending.has(msg.id)) { pending.get(msg.id)(msg); pending.delete(msg.id); }
    };
    async function command(method, params) {
      const seq = ++id;
      const reply = new Promise(resolve=>pending.set(seq,resolve));
      ws.send(JSON.stringify({id:seq,method,params}));
      const msg = await reply;
      assert.ok(!msg.error && !msg.result.exceptionDetails, JSON.stringify(msg.error || msg.result.exceptionDetails));
      return msg.result;
    }
    async function evaluate(expression) {
      return (await command('Runtime.evaluate', {expression,returnByValue:true,awaitPromise:true})).result.value;
    }
    async function wait(expression) {
      for(let i=0;i<100;i++) {
        if(await evaluate(expression)) return;
        await new Promise(resolve=>setTimeout(resolve,25));
      }
      throw Error('Timed out waiting for '+expression);
    }
    async function choose(selector,value) {
      await evaluate(`(()=>{const e=document.querySelector(${JSON.stringify(selector)});e.value=${JSON.stringify(value)};e.dispatchEvent(new Event("change"));})()`);
    }
    await wait('typeof DeckLabControlSlots==="object"');
    if (usbOnly) {
      await command('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
      await evaluate(`window.wiringSaved = 0;
        window.addEventListener('decklab-wiring-saved', () => window.wiringSaved++);
        DeckLabControlSlots.open()`);
      const select = id => `document.querySelector('#wiring-local-${id}')`;
      const save = `document.querySelector('.wiring-local button.pri')`;
      const allowAI = select('allow-agent');
      const closed = '!document.querySelector(".wiring-dialog")';
      assert.equal(await evaluate(select('controller') + '.value'), usbController.key);
      assert.match(await evaluate(select('controller') + '.selectedOptions[0].textContent'), /USB controller · COM14/);
      const overview = 'document.querySelector(".wiring-overview")';
      assert.match(await evaluate(overview + '.textContent'), /Beta.*USB controller.*槽位 3/);
      await evaluate(overview + '.querySelector("button").click()');
      assert.equal(await evaluate(select('board') + '.value'), 'B');
      assert.equal(await evaluate(select('slot') + '.value'), '3');
      assert.equal(await evaluate(allowAI + '.checked'), false, 'keep the saved opt-out');
      await choose('#wiring-local-board', '');
      assert.equal(await evaluate(allowAI + '.checked'), false, 'no target selected');
      assert.deepEqual(await evaluate(`Array.from(${select('slot')}.options).slice(1).map(option => [option.value, option.disabled])`),
        [['0',false], ['1',false], ['2',false], ['3',true]]);
      assert.equal(await evaluate(save + '.disabled'), true);
      assert.equal(await evaluate('document.querySelector(".wiring-network").open'), false);
      assert.match(await evaluate('document.querySelector(".wiring-local").textContent'), /槽位 0 电源键按 1 秒唤醒、3 秒开机、8 秒关机/);
      assert.equal(await evaluate(`(() => {
        const dialog = document.querySelector('.wiring-dialog');
        const body = document.querySelector('.wiring-body');
        return dialog.getBoundingClientRect().width <= window.innerWidth && body.scrollWidth <= body.clientWidth;
      })()`), true);
      await choose('#wiring-local-board','A');
      assert.equal(await evaluate(allowAI + '.checked'), true, 'new board defaults to allowed');
      await choose('#wiring-local-board','B');
      assert.equal(await evaluate(allowAI + '.checked'), false, 'switching back restores the saved opt-out');
      await choose('#wiring-local-board','A');
      assert.equal(await evaluate(save + '.disabled'), true);
      await choose('#wiring-local-slot','0');
      assert.equal(await evaluate(select('fallback')), null);
      await evaluate(save + '.click()');
      await wait(closed);
      const serialSave = {action:'save-serial', revision:'v1', controller_key:usbController.key,
        connection_id:usbController.connection_id, serial:'A', slot:0, allow_agent:true};
      assert.deepEqual(usbRequests, [{action:'list', serial:''}, serialSave]);

      usbNetworkAvailable = true;
      await evaluate('DeckLabControlSlots.open("A")');
      assert.match(await evaluate(select('fallback') + '.textContent'), /已保存的 Home Assistant 接线/);
      await choose('#wiring-local-slot','1');
      assert.match(await evaluate(select('fallback') + '.textContent'), /已保存的 Home Assistant 接线/);
      await choose('#wiring-local-slot','0');
      await evaluate(save + '.click()');
      await wait(closed);
      assert.deepEqual(usbRequests.slice(2), [{action:'list', serial:'A'}, serialSave]);

      await evaluate('DeckLabControlSlots.open("A")');
      assert.match(await evaluate(select('fallback') + '.textContent'), /已保存的 Home Assistant 接线/);
      await evaluate('document.querySelector(".wiring-local .ft-actions button").click()');
      await wait(closed);
      assert.deepEqual(usbRequests.slice(4), [{action:'list', serial:'A'}, {action:'remove-serial', revision:'v1', serial:'A'}]);
      assert.equal(await evaluate('window.wiringSaved'), 3);
      assert.equal(await evaluate('window.confirmCalls'), 1);
      usbController.number = 2;
      usbController.label = 'ESPHome #2';
      await evaluate(`DeckLabControlSlots.open(null, ${JSON.stringify({key:usbController.key,connection_id:usbController.connection_id})})`);
      await wait(`!!${select('board')}`);
      assert.equal(await evaluate(select('controller') + '.value'), usbController.key);
      assert.match(await evaluate(select('controller') + '.selectedOptions[0].textContent'), /ESPHome #2 · COM14/);
      assert.equal(await evaluate('document.querySelector("#wiring-controller-number").value'), '2');
      assert.equal(await evaluate('document.querySelector("#wiring-controller-number").closest(".wiring-source").querySelector("button").disabled'), true);
      assert.equal(await evaluate('document.querySelector(".wiring-network").open'), false);
      await choose('#wiring-local-board','A');
      await choose('#wiring-local-slot','0');
      assert.equal(await evaluate(allowAI + '.checked'), true);
      await evaluate(allowAI + '.click()');
      assert.equal(await evaluate(save + '.disabled'), false);
      await evaluate(`(() => {
        const input = document.querySelector('#wiring-controller-number');
        input.value = '7'; input.dispatchEvent(new Event('input', {bubbles:true}));
      })()`);
      assert.equal(await evaluate(save + '.disabled'), true);
      await evaluate('document.querySelector("#wiring-controller-number").closest(".wiring-source").querySelector("button").click()');
      await wait('window.wiringSaved === 4');
      assert.deepEqual(usbRequests.at(-1), {action:'number-serial', revision:'v1', controller_key:usbController.key,
        connection_id:usbController.connection_id, number:7});
      assert.equal(await evaluate(save + '.disabled'), false);
      await evaluate(save + '.click()');
      await wait(closed);
      assert.deepEqual(usbRequests.at(-1), {...serialSave, allow_agent:false});
      await evaluate('DeckLabControlSlots.open("A")');
      assert.equal(await evaluate(allowAI + '.checked'), false, 'manual opt-out survives reopening');
      await evaluate('document.querySelector(".wiring-dialog").close()');
      await wait(closed);
      fullController = true;
      const start = usbRequests.length;
      const savedBeforeButtons = await evaluate('window.wiringSaved');
      await evaluate('DeckLabControlSlots.open(null, {key:"pending",connection_id:"uart"}, null, "COM8")');
      assert.deepEqual(await evaluate(`Array.from(${select('slot')}.options).slice(1).map(o=>o.disabled)`),
        [false,false,false,false]);
      await choose('#wiring-local-slot','0');
      assert.equal(await evaluate(save + '.disabled'), false);
      assert.ok(await evaluate(`${select('slot')}.selectedOptions[0].textContent.includes("DEMO-BOARD-0")`));
      for (const width of [360, 1280]) {
        await command('Emulation.setDeviceMetricsOverride', {width, height:844, deviceScaleFactor:1, mobile:width < 600});
        assert.equal(await evaluate(`(() => {
          const dialog = document.querySelector('.wiring-dialog');
          const body = dialog.querySelector('.wiring-body');
          return body.scrollWidth <= body.clientWidth && dialog.scrollWidth <= dialog.clientWidth
            && [...dialog.querySelectorAll('.wiring-slot-control button')].every(button => button.offsetHeight && !button.disabled);
        })()`), true, 'full slot controls fit the available width');
      }
      await evaluate('document.querySelector("#wiring-slot-reset").click()');
      await wait('document.querySelector(".wiring-reset-receipt")?.textContent.includes("控制器已确认复位")');
      await evaluate('document.querySelector("#wiring-slot-download").click()');
      await wait('document.querySelector(".wiring-reset-receipt")?.textContent.includes("控制器已确认下载模式请求")');
      assert.deepEqual(usbRequests.slice(start).map(row=>row.action), ['list','control-serial-slot','control-serial-slot']);
      assert.deepEqual(usbRequests.slice(start+1).map(row=>row.command), ['reset','enter-download']);
      assert.ok(usbRequests.slice(start+1).every(row=>row.expected_serial==='DEMO-BOARD-0' && row.slot===0 && !row.connection_id));
      assert.notEqual(usbRequests.at(-2).request_id, usbRequests.at(-1).request_id);
      assert.equal(await evaluate('window.wiringSaved'), savedBeforeButtons, 'physical commands do not edit wiring');
      await evaluate('document.querySelector(".wiring-dialog").close()');
      await wait(closed);
      const quickStart = usbRequests.length;
      await evaluate('DeckLabControlSlots.open({controlOnly:true})');
      assert.equal(await evaluate('document.querySelector(".wiring-quick-slot").querySelectorAll("select").length'), 2);
      assert.equal(await evaluate('document.querySelector("#wiring-slot-reset").disabled'), true);
      assert.equal(await evaluate('document.querySelector("#wiring-slot-download").disabled'), true);
      assert.doesNotMatch(await evaluate('document.querySelector(".wiring-quick-slot").textContent'), /批量识别|Home Assistant|允许 AI|保存接线/);
      await choose('#wiring-local-slot','3');
      for (const width of [360, 1280]) {
        await command('Emulation.setDeviceMetricsOverride', {width, height:844, deviceScaleFactor:1, mobile:width < 600});
        assert.equal(await evaluate(`(() => {
          const dialog = document.querySelector('.wiring-quick-slot');
          const body = dialog.querySelector('.wiring-body');
          return [dialog,body].every(el => el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight)
            && [...dialog.querySelectorAll('.wiring-slot-control button')].every(button => button.offsetHeight && !button.disabled);
        })()`), true, 'single slot commands should be visible without scrolling');
      }
      assert.deepEqual(usbRequests.slice(quickStart).map(row => row.action), ['list']);
      console.log('Chromium passed USB-only wiring, zero-based slots, mobile layout and existing HA wiring');
      return;
    }
    await command('Emulation.setDeviceMetricsOverride', {width:1440,height:900,deviceScaleFactor:1,mobile:false});
    await evaluate('DeckLabControlSlots.open()');
    const rows = 'document.querySelectorAll(".wiring-row")';
    const controllerSelect = '.wiring-source select';
    await choose(controllerSelect,'North');
    await wait(rows+'.length===4');
    assert.equal(await evaluate(rows+'.length'),4, await evaluate('document.querySelector(".wiring-footer").textContent'));
    assert.deepEqual(await evaluate('Array.from('+rows+', row => row.querySelector("strong").textContent)'),
                     ['槽位 0','槽位 1','槽位 2','槽位 3']);
    assert.match(await evaluate(rows+'[0].textContent'), /电源按键/);
    assert.doesNotMatch(await evaluate(rows+'[1].textContent'), /电源按键/);
    async function type(selector,value) {
      await evaluate(`(()=>{ const e=document.querySelector(${JSON.stringify(selector)}); e.focus();
        e.value=${JSON.stringify(value)}; e.dispatchEvent(new Event('input', {bubbles:true})); })()`);
    }
    await choose('[aria-label="槽位 0 的板卡"]','A');
    assert.equal(await evaluate(rows+'[0].querySelector("input[type=checkbox]").checked'),true);
    await evaluate('document.querySelector(".wiring-footer button").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[0],{'North/0':{serial:'A',allow_agent:true}});

    await evaluate('DeckLabControlSlots.open()');
    await choose(controllerSelect,'South');
    await wait(rows+'.length===4');
    assert.deepEqual(await evaluate('Array.from('+rows+', row => row.querySelector("strong").textContent)'),
                     ['槽位 1','槽位 2','槽位 3','槽位 4']);
    await type('.wiring-dialog input[type=search]', 'COM9');
    assert.equal(await evaluate('document.querySelector("[aria-label=\\"槽位 1 的板卡\\"]").options.length'),2);
    assert.equal(await evaluate('document.activeElement.matches(".wiring-dialog input[type=search]")'),true);
    await choose('[aria-label="槽位 1 的板卡"]','B');
    await evaluate('document.querySelector(".wiring-footer button").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[1],{'South/1':{serial:'B',allow_agent:true}});
    await evaluate('DeckLabControlSlots.open("A")');
    await wait(rows+'.length===4');
    await evaluate(rows+'[2].querySelector("button").click()');
    await evaluate('document.querySelector(".wiring-footer button").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[2],{'North/0':{serial:'',allow_agent:false},'North/2':{serial:'A',allow_agent:true}});
    handoff = {key:'North/2', origin};
    const confirmations = await evaluate('window.confirmCalls');
    await evaluate('DeckLabControlSlots.open("C")');
    await wait('!!document.querySelector(".wiring-handoff")');
    assert.match(await evaluate('document.querySelector(".wiring-handoff").textContent'),/已选槽位 2.*A → C/);
    assert.equal(await evaluate('document.querySelector(".wiring-footer button").textContent'),'确认换板接线');
    assert.equal(await evaluate('document.querySelector(".wiring-row[data-current] select").value'),'C');
    assert.equal(saved.length,3);
    await evaluate('document.querySelector(".wiring-footer button").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[3],{'North/2':{serial:'C',allow_agent:true}});
    assert.equal(await evaluate('window.confirmCalls'),confirmations);
    handoff = undefined;
    bindings.set('North/1',{serial:'A'});
    await evaluate('DeckLabControlSlots.open(null,{key:"pending-uart",connection_id:"fixture-connection"})');
    assert.equal(await evaluate('document.querySelector(".wiring-footer button").disabled'),true);
    await choose(controllerSelect,'South');
    await wait(rows+'.length===4');
    assert.match(await evaluate(rows+'[0].textContent'),/原板卡在线/);
    assert.equal(await evaluate('Boolean('+rows+'[0].querySelector("button"))'),false);
    await choose(controllerSelect,'North');
    await wait(rows+'.length===4');
    assert.equal(await evaluate(rows+'[1].querySelector("button").disabled'),false);
    await evaluate(rows+'[1].querySelector("button").click()');
    await wait('document.querySelector(".wiring-footer").textContent.includes("NEW-BOARD")');
    assert.equal(activated.length,1);
    assert.equal(activated[0].slot,'North/1');
    assert.equal(activated[0].connection_id,'fixture-connection');
    assert.equal(saved.length,4);
    const allowAgent = rows+'[1].querySelector("input[type=checkbox]")';
    assert.equal(await evaluate(allowAgent+'.checked'),true);
    await evaluate(allowAgent+'.click()');
    await evaluate('document.querySelector(".wiring-footer button").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[4],{'North/1':{serial:'NEW-BOARD',allow_agent:false}});

    await command('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await evaluate('DeckLabControlSlots.open()');
    await choose(controllerSelect,'North');
    await wait(rows+'.length===4');
    assert.equal(await evaluate(`(() => {
      const row = document.querySelector('.wiring-row');
      const dialog = document.querySelector('.wiring-dialog');
      return getComputedStyle(row).gridTemplateColumns.split(' ').length === 2
        && dialog.getBoundingClientRect().width <= window.innerWidth;
    })()`), true);
    await type('.wiring-dialog input[type=password]', 'transient-fixture-token');
    await choose('.wiring-dialog input[type=url]', 'https://delayed.example.test');
    assert.equal(await evaluate('document.querySelector(".wiring-dialog input[type=password]").value'), '');
    await evaluate('document.querySelector(".wiring-source button").click()');
    await wait('document.querySelector(".wiring-footer").textContent.includes("正在读取接线")');
    await choose('.wiring-dialog input[type=url]', origin);
    await choose(controllerSelect,'North');
    await evaluate('document.querySelectorAll(".wiring-source button")[1].click()');
    await wait(rows+'.length===1');
    assert.match(await evaluate(rows+'[0].textContent'), /仅有已存记录.*接管旧接线/);
    assert.equal(await evaluate(rows+'[0].querySelector("select").value'), 'LEGACY');
    assert.equal(typeof delayedScan, 'function');
    delayedScan();
    await wait('window.lateScanParsed === true');
    assert.match(await evaluate(rows+'[0].textContent'), /槽位 0.*接管旧接线/);
    assert.doesNotMatch(await evaluate('document.querySelector(".wiring-body").textContent'), /槽位 9/);
    await evaluate(rows+'[0].querySelector("button").click()');
    await evaluate('document.querySelector(".wiring-footer button.pri").click()');
    await wait('!document.querySelector(".wiring-dialog")');
    assert.deepEqual(saved[5],{'North/0':{serial:'LEGACY',allow_agent:false}});
    assert.equal(savedScopes[5], 'saved-scan');
    console.log('Chromium passed slot numbering, board moves, replacement identification, saved wiring, stale scans and mobile layout');
  } finally {
    if (delayedScan) delayedScan();
    if(ws) ws.close();
    await stopBrowser(chrome);
    server.close(); fs.rmSync(profile,{recursive:true,force:true,maxRetries:5});
  }
}
test().catch(error=>{console.error(error);process.exitCode=1;});
