'use strict';

// The Web workbench runs unchanged. Driver actions and devices are only
// synthetic fixtures, and a dropped HTTP response never triggers real I/O.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

function fixture() {
  const requests = [], receipts = new Map();
  const probe = {
    id:'probe', label:'Probe A', type:'jtag', protocol:'cmsis-dap', binding:'auto', display:'device',
    revision:'a'.repeat(64), generation:'fixture-probe-1', usb_path:'2-1.2', mode:'exclusive',
    board_policy:'respect', conflicts:['serial','flash'], state:'available', sessions:[], allow_agent:true,
    actions:[{id:'sample', label:'Read ID', params:{
      speed:{type:'integer', min:1, max:20, required:true},
      trace:{type:'boolean'}, tap:{type:'string', enum:['cpu','debug'], required:true}
    }}]
  };
  const station = {...probe, id:'meter', label:'Power meter', type:'meter', protocol:'usb', mode:'shared',
    binding:'standalone', display:'station', board_policy:'independent', conflicts:[],
    sessions:[{state:'active', actor:'peer', own:false, expires:2000000000}]};
  const port = {...probe, id:'port-probe', label:'Probe B', binding:'manual', state:'unbound', board_policy:'independent', allow_agent:false};
  const recovery = {id:'recovery/' + 'd'.repeat(24), label:'probe · retired', binding:'standalone', display:'station',
    type:'unavailable', protocol:'—', mode:'exclusive', state:'recovery', revision:'d'.repeat(64),
    board_policy:'independent', conflicts:[], actions:[],
    sessions:[{state:'recovery', actor:'previous-owner', session_id:'c'.repeat(24), own:false}]};
  const channels = [probe, station, port, recovery];
  let devices, board, uart, owner, interrupt = false, original;
  let authorized = true, holdList = false, deliver;
  function attach(rows) {
    devices = rows;
    board = rows[0];
    uart = rows[4];
    Object.assign(board, {management_mode:'board',connection_id:'a'.repeat(24)});
    Object.assign(uart, {label:'Bench A', state:'online', management_mode:'port', connection_id:'b'.repeat(24)});
    Object.assign(probe, {device:board.key,serial:board.serial, connection_id:board.connection_id});
  }
  function device(row, channel) {
    const {actions, generation, revision, allow_agent, ...summary} = channel;
    return {...row, task_busy:false, session_counts:{}, extension_channels:[{...summary,
      sessions:channel.sessions.map(({actor, state, expires}) => ({actor,state,expires})),
      state:channel.state === 'available' ? 'configured' : channel.state}]};
  }
  function serve(req, res, url, json) {
    if (url.pathname === '/api/access') {
      json({extension_channels_authorized:authorized});
      return true;
    }
    if (url.pathname === '/api/devices') {
      json({extension_channels_enabled:true,
        devices:devices.map(row => row === board ? device(row, probe) : row === uart && port.device ? device(uart,port) : row)});
      return true;
    }
    if (url.pathname !== '/api/channels') return false;
    let body = '';
    req.on('data', b => { body += b; });
    req.on('end', () => {
      const data = JSON.parse(body);
      const {action, client_id, request_id} = data;
      requests.push({...data, header:req.headers['x-decklab-client-id']});
      if (action === 'list') {
        const rows = channels.filter(c => (!data.channel || c.id === data.channel) && (!data.serial || c.serial === data.serial)
          && (!data.connection_id || data.connection_id === c.connection_id));
        const respond = () => json({can_manage:true, channels:rows.map(c => c !== probe ? c :
          {...c, sessions:c.sessions.map(s => ({...s, own:client_id === owner}))})});
        if (holdList) { deliver = respond; return; }
        return respond();
      }
      if (action === 'status') {
        if (interrupt && request_id === original) return json({request_id, state:'unknown', action:'call'});
        return json(receipts.get(request_id));
      }
      if (receipts.has(request_id)) return json(receipts.get(request_id));
      const receipt = {request_id, action, state:'completed'};
      if (action === 'bind') {
        const selected = data.serial ? board : data.connection_id ? uart : undefined;
        Object.assign(port, {management_mode:selected?.management_mode, connection_id:selected?.connection_id,
          serial:selected?.serial || undefined, device:selected?.key, state:selected ? 'available' : 'unbound', display:data.display});
      } else if (action === 'recover') {
        channels.splice(channels.indexOf(recovery), 1);
      } else if (action === 'open') {
        receipt.session_id = '1'.repeat(24);
        if (data.channel === 'probe') {
          owner = client_id;
          probe.state = 'busy';
          probe.sessions = [{actor:'web', state:'active', session_id:receipt.session_id, expires:2000000000}];
        }
      } else if (action === 'call') {
        receipt.result = {id:'fixture-id', output:'<img src=x>'};
        receipts.set(request_id, receipt);
        if (interrupt) {
          original = request_id;
          return json({action:'call', request_id:'f'.repeat(32), state:'completed'});
        }
        // Begin the response before disconnecting. Cutting a pooled socket
        // before the first byte can trigger HTTP transport-level retries.
        res.writeHead(200, {'Content-Type':'application/json'});
        return res.write('{"request_id":', () => res.destroy());
      } else if (action === 'renew') {
        receipt.expires = probe.sessions[0].expires = 2000000010;
        // Simulate a connection lost before headers. A network-level retry
        // must have the original request id and see its existing receipt.
        receipts.set(request_id, receipt);
        return res.destroy();
      } else if (action === 'close') {
        probe.sessions = [];
        probe.state = 'available';
      }
      receipts.set(request_id, receipt);
      json(receipt);
    });
    return true;
  }

  async function run({evaluate, rpc, out, delay}) {
    const inspect = expression => evaluate('(() => {const d=document.querySelector("#extension-channels-dialog"), ' +
      'button = text => [...d.querySelectorAll("button")].find(b => b.innerText === text);return (' + expression + ');})()');
    async function wait(condition) {
      for (let i = 0; i < 120; i++) {
        if (await inspect(condition)) return;
        await delay(50);
      }
      throw new Error('Timed out: ' + condition + ' in ' + await inspect('d.innerText'));
    }
    const shot = async name => {
      const image = await rpc('Page.captureScreenshot', {format:'png'});
      fs.writeFileSync(path.join(out, 'channel-' + name + '.png'), Buffer.from(image.data, 'base64'));
    };
    const click = label => inspect('button(' + JSON.stringify(label) + ').click()');
    const selectDevice = async key => {
      await evaluate('document.querySelector(\'#grid [data-key="' + key + '"]\').click()');
      await wait('!!document.getElementById("b-transport")');
      await evaluate('document.getElementById("b-transport").click()');
    };
    const ready = 'd.open && d.querySelector("fieldset:enabled")';
    const openStation = () => evaluate('document.getElementById("b-extension-channels").click()');
    const calls = action => requests.filter(r => r.action === action);
    const set = (name, value) => inspect('d.querySelector(\'[name="' + name + '"]\').value = ' + JSON.stringify(value));
    await selectDevice(board.key);
    await wait('!!document.querySelector("#transport-panel [data-channel=probe]")');
    assert.equal(requests.length, 0, 'inventory and availability do not probe');
    await shot('snapshot');
    await evaluate('document.querySelector("#transport-panel [data-channel=probe]").click()');
    await wait(ready + ' && !!button("打开通路")');
    assert.equal(calls('list')[0].serial, board.serial);
    assert.equal(calls('list')[0].channel, probe.id);
    assert.equal(calls('list')[0].connection_id, board.connection_id);
    assert.ok(await inspect('d.innerText.includes("已开启 MCP，仍需对应授权")'));
    await click('打开通路');
    await wait(ready + ' && !!button("执行动作")');
    const opened = calls('open')[0];
    assert.equal(opened.connection_id, board.connection_id);
    assert.equal(opened.generation, probe.generation);
    assert.equal(opened.revision, probe.revision);
    assert.equal(opened.serial, board.serial);
    await set('field-speed', '99');
    await click('执行动作');
    assert.equal(calls('call').length, 0);
    await set('field-speed', '4');
    await set('field-tap', 'cpu');
    await set('field-trace', 'false');
    await click('执行动作');
    await wait(ready + ' && !!d.querySelector("pre")');
    assert.equal(calls('call').length, 1);
    assert.deepEqual(calls('call')[0].params, {speed:4,tap:'cpu',trace:false});
    assert.equal(calls('status')[0].request_id, calls('call')[0].request_id);
    assert.equal(await inspect('!!d.querySelector("img")'), false);
    assert.equal(calls('list').length, 2, 'a successful call does not launch additional probes');
    await shot('result');
    interrupt = true;
    await click('执行动作');
    await wait('!!button("查询结果") && button("执行动作").matches(":disabled")');
    assert.equal(calls('status')[1].request_id, original);
    assert.ok(await inspect('sessionStorage.getItem("decklab.extension-channels").includes("' + original + '")'));
    assert.ok(!await inspect('/sample|speed|fixture-id|session_id/.test(sessionStorage.getItem("decklab.extension-channels"))'));
    interrupt = false;
    await rpc('Page.reload');
    await wait('document.readyState === "complete" && document.querySelector("#b-extension-channels")?.hidden === false && !d.open');
    await openStation();
    await wait(ready + ' && !!button("续期") && !!d.querySelector("pre")');
    assert.equal(calls('status')[2].request_id, original);
    assert.equal(calls('call').length, 2);
    assert.notEqual(await evaluate('DeckLabUI.clientId'), opened.client_id, 'keyboard identity changed');
    await click('续期');
    await wait(ready + ' && !!d.querySelector(".channel-receipt")');
    assert.equal(calls('renew')[0].client_id, opened.client_id);
    assert.equal(calls('renew')[0].session_id, '1'.repeat(24));
    assert.equal(new Set(calls('renew').map(r => r.request_id)).size, 1);
    assert.ok(calls('renew').length > 1 || calls('status').at(-1).request_id === calls('renew')[0].request_id);
    await click('关闭通路');
    await wait(ready + ' && !!button("打开通路")');
    await inspect('d.querySelectorAll("nav button")[1].click()');
    assert.ok(await inspect('!!button("打开通路") && !button("执行动作") && d.innerText.includes("peer")'));
    await inspect('d.querySelectorAll("nav button")[2].click()');
    assert.ok(await inspect('d.innerText.includes("未启用 MCP 访问")'));
    await inspect('d.querySelector("[name=target]").value=[...d.querySelectorAll("[name=target] option")].find(o=>o.innerText.includes("musepi2")).value');
    await inspect('d.querySelector("[name=display]").click()');
    await click('保存绑定');
    await wait(ready + ' && !!button("打开通路")');
    assert.equal(calls('bind')[0].serial, board.serial);
    assert.equal(calls('bind')[0].connection_id, board.connection_id);
    assert.equal(calls('bind')[0].display, 'station');
    await inspect('d.querySelector("summary").click()');
    await evaluate('window.confirm = () => true');
    await click('解除绑定');
    await wait(ready + ' && d.querySelector("details").open && !button("打开通路")');
    assert.equal(calls('bind')[1].serial, '');
    assert.ok(!('connection_id' in calls('bind')[1]));
    await inspect('d.querySelector("[name=display]").click()');
    await inspect('d.querySelector("[name=target]").value=[...d.querySelectorAll("[name=target] option")].find(o=>o.innerText.includes("Bench A")).value');
    await shot('bind');
    await click('保存绑定');
    await wait(ready + ' && !!button("打开通路")');
    const bound = calls('bind')[2];
    assert.equal(bound.connection_id, uart.connection_id);
    assert.equal(bound.display, 'device');
    assert.ok(!('serial' in bound));
    await click('打开通路');
    await wait(ready + ' && !!d.querySelector(".channel-receipt")');
    assert.equal(calls('open')[1].connection_id, uart.connection_id);
    assert.ok(!('serial' in calls('open')[1]));
    await inspect('d.querySelectorAll("nav button")[3].click()');
    assert.ok(await inspect('d.innerText.includes("probe · retired") && !button("打开通路")'));
    await click('释放占用');
    assert.equal(calls('recover').length, 0);
    await inspect('d.querySelector("[name=stopped]").click()');
    await click('释放占用');
    await wait('d.querySelectorAll("nav button").length === 3 && !button("释放占用")');
    assert.equal(calls('recover')[0].process_stopped_confirmed, true);
    assert.equal(calls('recover')[0].session_id, 'c'.repeat(24));
    assert.ok(requests.every(r => r.header === r.client_id && r.header === opened.client_id));
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:760,deviceScaleFactor:1,mobile:false});
    await evaluate("DeckLabI18n.setLocale('en')");
    await inspect('d.querySelectorAll("nav button")[2].click()');
    await wait('!!button("Open channel")');
    assert.ok(await inspect('d.scrollWidth<=d.clientWidth && d.querySelector(".channel-detail").scrollWidth<=d.querySelector(".channel-detail").clientWidth'));
    await shot('mobile');
    await inspect('d.close()');
    await selectDevice(uart.key);
    await wait('!!document.querySelector("#transport-panel [data-channel=port-probe]")');
    assert.equal(await evaluate('document.querySelector("#transport-panel .transport-board")'), null);
    await evaluate('document.querySelector("#transport-panel [data-channel=port-probe]").click()');
    await wait(ready + ' && !!button("Open channel")');
    assert.equal(calls('list').at(-1).connection_id, uart.connection_id);
    assert.ok(!('serial' in calls('list').at(-1)));
    uart.connection_id = 'c'.repeat(24);
    await wait('!d.open');
    // An outdated discovery response must not revive the dialog after a
    // permission change, or leak an owner's results into the new view.
    holdList = true;
    await openStation();
    await wait('d.open && !!d.querySelector(".channel-detail [role=status]")');
    authorized = false;
    await evaluate('document.dispatchEvent(new Event("visibilitychange"))');
    await wait('!d.open && document.querySelector("#b-extension-channels").hidden');
    assert.ok(deliver);
    deliver();
    await delay(100);
    assert.ok(await inspect('!d.open && !d.innerText'));
    assert.equal(calls('call').length, 2, 'reloading the page does not repeat a command');
  }
  return {attach, serve, run};
}
module.exports = {fixture};
