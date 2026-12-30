'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

function fixture() {
  const slow = {target_id:'usb-slow', target_generation:'generation-a', label:'Fixture A <K1>',
    chip:'k1', serial:'FIXTURE-A', mode:'bootrom', usb:{port_path:[1,2,3]}, usb_link_speed:3, present:true};
  const fast = {target_id:'usb-fast', target_generation:'generation-b', label:'Fixture B',
    chip:'k3', serial:'FIXTURE-B', mode:'loader', usb:{port_path:[2,4]}, usb_link_speed:4, present:true};
  const targets = [slow, fast], enumerations = [], probes = [], capabilityReads = [];
  let pending = null, nextTarget = null, readTask = null, probeError = '';
  const identity = {starts:[], cancels:[], polls:[]};
  function capabilities(target) {
    return {supported:target.supported !== false, can_upload:target.supported !== false, chip:target.chip,
      board_serial:target.serial, serial:target.serial, target_id:target.target_id, target_generation:target.target_generation,
      modes:['full','partitions'], reason:target.reason, binding_revision:1, storages:[], artifacts:[],
      eeprom_identity_supported:target.eeprom_identity_supported, eeprom_identity_write_supported:false,
      stream_flash_supported:target === fast, stream_flash_extended:true};
  }
  function serve(req, res, url, json) {
    if (req.method === 'GET' && url.pathname === '/api/flash-discover') {
      enumerations.push(targets.map(target => [target.target_id, target.usb_link_speed, target.usb.port_path.join('.')]));
      json({available:true, targets});
      return true;
    }
    if (req.method === 'GET' && url.pathname === '/api/flash-capabilities' && url.searchParams.has('target_id')) {
      const target = targets.find(row => row.target_id === url.searchParams.get('target_id')
        && row.target_generation === url.searchParams.get('target_generation'));
      if (!target) { res.statusCode = 409; json({error:'Simulated attachment changed'}); }
      else { capabilityReads.push([target.target_id, target.target_generation]); json(capabilities(target)); }
      return true;
    }
    if (req.method === 'GET' && url.pathname === '/api/tasks') {
      json({tasks:[]});
      return true;
    }
    if (req.method === 'GET' && url.pathname === '/api/task' && readTask && url.searchParams.get('id') === readTask.id) {
      identity.polls.push(url.searchParams.get('target_id'));
      json({task:readTask});
      return true;
    }
    if (req.method !== 'POST' || !['/api/flash-target','/api/task-cancel'].includes(url.pathname)) return false;
    let raw = '';
    req.on('data', data => {raw += data;});
    req.on('end', () => {
      const body = JSON.parse(raw);
      if (url.pathname === '/api/task-cancel') {
        identity.cancels.push(body);
        readTask = {...readTask, state:'cancelled', cancel_requested:true};
        json({task:readTask});
        return;
      }
      if (body.action === 'eeprom-read') {
        identity.starts.push(body);
        readTask = {id:'fixture-read',request_id:body.request_id,kind:'flash-inspect',state:'running',
          progress:{phase:'preparing-loader',done:3,total:4},
          flash:{operation:body.action,target_id:body.target_id,target_generation:body.target_generation}};
        if (body.target_generation === 'replacement') {
          const target = targets.find(row => row.target_id === body.target_id);
          readTask = {...readTask, id:'fixture-new-read', state:'completed', result:{
            operation:body.action, target_id:body.target_id, target_generation:body.target_generation,
            usb:target.usb, serial:'FIXTURE-NEW', mac:'02:00:00:00:00:01'}};
        }
        json({task:readTask});
        return;
      }
      probes.push(body);
      const target = targets.find(row => row.target_id === body.target_id && row.target_generation === body.target_generation);
      if (!target) {
        res.statusCode = 409;
        json({error:'Simulated attachment changed'});
        return;
      }
      if (probeError) {
        res.statusCode = 409;
        json({error:probeError,task_id:'fixture-probe',cleanup_confirmed:true});
        probeError = '';
        return;
      }
      const result = {target:structuredClone(target), capabilities:capabilities(target)};
      if (nextTarget) { Object.assign(result.target, nextTarget); nextTarget = null; }
      if (pending?.id === target.target_id) {
        pending.release = () => json(result);
        pending = null;
      } else json(result);
    });
    return true;
  }
  return {targets, slow, fast, enumerations, probes, capabilityReads, serve, identity,
    rejectPairing() {probeError = "USB board serial does not match the paired console's board serial";},
    unexpectedTarget(fields) {nextTarget = fields;},
    hold(id) {pending = {id}; return pending;}
  };
}

async function run({evaluate, rpc, out, mock, posts}) {
  const {slow, fast} = mock, frames = [];
  const browser = (await rpc('Browser.getVersion')).product;
  const read = () => evaluate(`(() => {
    const byId = id => document.getElementById(id);
    const select = byId('fl-device');
    if (!select) return {open:false};
    return {open:byId('flash-dialog').open, flow:byId('flash-dialog').dataset.flow, selected:select.value,
      locked:select.disabled, options:Array.from(select.options, opt => [opt.value,opt.textContent]),
      board:byId('fl-board').textContent, speed:byId('fl-usb-speed').textContent,
      fastVisible:!byId('fl-usb-fast').hidden && !byId('fl-usb-link').hidden,
      hint:byId('fl-usb-hint').textContent, urlWritable:!byId('fl-fast-url').disabled,
      planning:!byId('fl-plan').disabled, writing:!byId('fl-start').disabled,
      status:byId('fl-status').textContent};
  })()`);
  const persist = extra => fs.writeFileSync(path.join(out,'receipt.json'), JSON.stringify({browser, frames,
    enumerations:mock.enumerations, probes:mock.probes, capabilityReads:mock.capabilityReads, otherPosts:posts,...extra},null,2)+'\n');
  async function until(fn, label) {
    for (let n=0;n<130;n++) {
      if (await fn()) return;
      await new Promise(resolve => setTimeout(resolve,60));
    }
    const last = await read();
    persist({failed:label,last});
    throw new Error(label + ' ' + JSON.stringify(last));
  }
  const click = id => evaluate('document.getElementById('+JSON.stringify(id)+').click()');
  async function open(flow) {
    const hasMenu = await evaluate("!!document.getElementById('b-home-flash-menu')");
    if (hasMenu) await click('b-home-flash-menu');
    await click(flow === 'normal' ? 'b-flash-discover' : 'b-fast-flash');
    await until(async () => {
      const v = await read();
      return v.open && v.flow === flow && !v.locked && v.options.length === 3;
    },'two attachments enumerated in '+flow);
  }
  async function choose(target) {
    const before = mock.probes.length;
    await evaluate(`(() => {
      const select=document.getElementById('fl-device');
      if (select.disabled) throw new Error('Target selection is locked');
      select.value=${JSON.stringify(target.target_id)};
      select.dispatchEvent(new Event('change',{bubbles:true}));
    })()`);
    await until(() => mock.probes.slice(before).some(p => p.target_id === target.target_id
      && p.target_generation === target.target_generation),'probe selected attachment '+target.target_id);
  }
  async function settled(target) {
    await until(async () => {
      const v=await read();
      return v.selected===target.target_id && !v.locked && v.board.includes(target.serial);
    },'capabilities applied to '+target.target_id);
  }
  async function frame(name) {
    const {data}=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(data,'base64'));
    frames.push({name,...await read()});
    persist({});
  }
  const waitPaint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const probeResponses = () => evaluate("performance.getEntriesByType('resource').filter(e => new URL(e.name).pathname==='/api/flash-target').length");

  await open('normal');
  const choices = Object.fromEntries((await read()).options);
  // The collapsed mobile picker puts the physical port before the board label.
  assert.match(choices[slow.target_id], /^USB 端口 1\.2\.3 .*K1.*SN FIXTURE-A.*bootrom.*Fixture A <K1>.*480 Mb\/s/);
  assert.match(choices[fast.target_id], /^USB 端口 2\.4 .*K3.*SN FIXTURE-B.*loader.*Fixture B.*5 Gb\/s/);
  assert.equal((await read()).selected,'');
  await choose(slow); await settled(slow);
  let view=await read();
  assert.match(view.board,/Fixture A <K1>.*USB 端口 1\.2\.3/);
  assert.match(view.speed,/USB 2\.0.*480 Mb\/s/);
  assert.match(view.hint,/BootROM/);
  assert.equal(view.fastVisible,false);
  await frame('01-bootrom-high-speed');

  await choose(fast); await settled(fast);
  view=await read();
  assert.match(view.board,/FIXTURE-B.*USB 端口 2\.4/);
  assert.match(view.speed,/USB 3\.0.*5 Gb\/s/);
  assert.equal(view.fastVisible,true);
  assert.doesNotMatch(view.hint,/BootROM/);
  await frame('02-loader-super-speed');

  mock.targets.reverse();
  await until(() => mock.enumerations.at(-1)?.[0][0] === fast.target_id,'normal USB poll returned reversed enumeration');
  await waitPaint();
  assert.equal((await read()).selected,fast.target_id);
  assert.equal(mock.probes.length,2,'reordering cannot probe a different device or restart the selected probe');
  await frame('03-reordered-physical-devices');

  const held=mock.hold(slow.target_id);
  await choose(slow);
  await until(() => typeof held.release === 'function','hold old target capability response');
  await click('fl-close');
  await open('fast');
  await choose(fast); await settled(fast);
  await until(async () => (await read()).urlWritable,'new target URL flash capabilities ready');
  const received=await probeResponses();
  held.release();
  await until(async () => await probeResponses() > received,'old probe response reached the browser');
  await waitPaint();
  view=await read();
  assert.equal(view.flow,'fast');
  assert.equal(view.selected,fast.target_id);
  assert.match(view.board,/FIXTURE-B.*USB 端口 2\.4/);
  assert.match(view.speed,/5 Gb\/s/);
  assert.equal(view.fastVisible,true);
  assert.equal(view.urlWritable,true);
  assert.doesNotMatch(view.status,/当前设备不支持/);
  await frame('04-stale-capability-response');

  fast.usb_link_speed=5;
  fast.usb.port_path=[2,4,1];
  await until(() => mock.enumerations.at(-1)?.[0][1] === 5,'next enumeration has updated link information');
  await until(async () => {
    const v=await read(), option=Object.fromEntries(v.options)[fast.target_id];
    return v.selected===fast.target_id && /10 Gb\/s/.test(v.speed) && /USB 端口 2\.4\.1/.test(v.board)
      && /USB 端口 2\.4\.1.*10 Gb\/s/.test(option);
  },'same-generation link change appears in both header and target picker');
  assert.equal((await read()).fastVisible,true);
  await frame('05-updated-negotiated-speed');
  fast.usb_link_speed=3;
  await until(async () => {
    const v=await read(), option=Object.fromEntries(v.options)[fast.target_id];
    return v.selected===fast.target_id && /480 Mb\/s/.test(v.speed) && /480 Mb\/s/.test(option) && !v.fastVisible;
  },'downgraded link hides uncompressed transfer hint on the same attachment');
  assert.deepEqual(mock.probes.map(p => [p.target_id,p.target_generation]),
    [slow,fast,slow,fast].map(t => [t.target_id,t.target_generation]));
  assert.deepEqual(posts,[],'the workflow only reads simulated target capabilities');
  await frame('06-downgraded-link');

  mock.unexpectedTarget({target_generation:'unrelated-generation'});
  await choose(slow);
  await until(async () => (await read()).status.includes('USB 刷机连接已变化'),'reject capabilities from a different USB connection');
  view = await read();
  assert.equal(view.planning,false);
  assert.equal(view.writing,false);
  await frame('07-unrelated-capability-reply');

  await click('fl-close');
  const unknown = [1, 2].map(n => ({...slow, target_id:'unknown-usb-' + n,
    target_generation:'unknown-generation-' + n, serial:'', usb:{port_path:[1, n]}}));
  mock.targets.splice(0, mock.targets.length, ...unknown);
  const oldProbe = mock.hold(unknown[0].target_id);
  await evaluate("document.querySelector('#grid .dev[data-key=musepi2]').click()");
  await click('b-device-fast-flash');
  await until(() => typeof oldProbe.release === 'function', 'board-scoped BootROM identification in flight');
  const beforeClose = mock.probes.length;
  const beforeReply = await probeResponses();
  await click('fl-close');
  oldProbe.release();
  await until(async () => await probeResponses() > beforeReply, 'closed workspace received the previous USB reply');
  await waitPaint();
  await new Promise(resolve => setTimeout(resolve, 200));
  assert.equal(mock.probes.length, beforeClose, 'one delayed BootROM reply must not probe another USB target after close');
  assert.equal((await read()).open, false);

  const paired = {...slow, target_id:'verified-bootrom', target_generation:'verified-bootrom-a',
    serial:'a1b2c3d4e5f60101', supported:false, reason:'temporary-loader-required'};
  mock.targets.splice(0, mock.targets.length, paired, fast);
  await click('b-device-fast-flash');
  await until(() => mock.capabilityReads.some(([target]) => target === paired.target_id),
    'use persisted capabilities for the verified BootROM even when writing is unavailable');
  assert.equal(mock.probes.length, beforeClose, 'same verified connection must not probe for a serial absent in BootROM');
  await until(async () => (await read()).board.includes(paired.serial), 'verified board displayed');

  const newer = {...fast, target_id:'boot-loader-usb3', target_generation:'boot-loader-usb3-b',
    serial:'', usb:{port_path:[4,2,3]}, usb_companion_path:paired.usb.port_path, usb_link_speed:4};
  mock.targets.splice(0, mock.targets.length, fast, newer);
  mock.unexpectedTarget({serial:paired.serial, supported:true});
  await until(async () => (await read()).board.includes('USB 端口 4.2.3'), 'verify and select the returned USB 3.0 loader');
  assert.deepEqual(mock.probes.slice(beforeClose).map(p => [p.target_id,p.target_generation,p.action]),
    [[newer.target_id,newer.target_generation,undefined]], 'another present board must not be probed or paired');
  await click('fl-close');

  const bare = {...fast, mode:'bootrom', target_generation:'unverified', serial:'', usb_link_speed:3,
    eeprom_identity_supported:true, supported:false, reason:'board-identity-read-required'};
  mock.targets.splice(0, mock.targets.length, slow, bare);
  await open('normal');
  await choose(bare);
  await until(() => evaluate("!!document.querySelector('#fl-identity[open] #fl-identity-read:enabled')"), 'identity read available');
  await click('fl-identity-read');
  await until(async () => mock.identity.polls.length && (await read()).status.includes('3/4'), 'RAM loader progress');
  assert.equal(await evaluate("document.querySelector('#fl-identity-read').textContent"),'读取中…');
  assert.doesNotMatch(await evaluate("document.querySelector('#fl-identity-location').textContent"), /请点击/);
  await frame('identity-reading');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:800,deviceScaleFactor:1,mobile:true});
  await waitPaint();
  assert.ok(await evaluate(`(() => {
    const button = document.querySelector('#fl-identity-cancel:enabled');
    if (!button) return false;
    button.scrollIntoView({block:'center'});
    const rect = button.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0 && rect.left >= 0 && rect.right <= innerWidth;
  })()`));
  await frame('identity-reading-narrow');
  await click('fl-identity-cancel');
  await until(async () => (await read()).status.includes('已取消'), 'cancellation confirmed by the original task');
  await frame('identity-cancelled');
  assert.equal(mock.identity.starts.length,1);
  assert.equal(mock.identity.cancels.length,1);
  assert.equal(mock.identity.cancels[0].target_id,bare.target_id);
  assert.equal(mock.identity.cancels[0].id,'fixture-read');
  assert.ok(mock.identity.polls.length >= 2 && mock.identity.polls.every(id => id === bare.target_id));
  await click('fl-close');
  await rpc('Emulation.clearDeviceMetricsOverride');
  const replacement = {...bare, mode:'loader', target_generation:'replacement', chip:'', label:'USB'};
  mock.targets.splice(0, mock.targets.length, slow, replacement);
  await open('normal');
  mock.rejectPairing();
  await choose(replacement);
  const pairing = () => evaluate("document.querySelector('#fl-pairing-hint').innerText");
  await until(async () => (await pairing()).includes('板号与串口记录不一致'), 'explain the blocked preview');
  await until(() => evaluate("!!document.querySelector('#fl-identity:not([hidden]) #fl-identity-read:enabled')"), 'replacement identity read available');
  if (!await evaluate("document.querySelector('#fl-identity').open")) {
    await evaluate("document.querySelector('#fl-identity summary').click()");
  }
  await click('fl-identity-read');
  await until(() => evaluate("document.querySelector('#fl-identity-current').textContent.includes('FIXTURE-NEW')"), 'read the replacement EEPROM');
  await waitPaint();
  assert.match(await pairing(), /「换板」.*重新检测 USB/);
  assert.equal((await read()).planning,false);
  assert.ok(await evaluate("document.querySelector('#fl-pairing-hint').getBoundingClientRect().height > 0"));
  await frame('usb-console-mismatch');
  await choose(slow);
  await settled(slow);
  assert.equal(await pairing(), '');
  await click('fl-close');
  persist({passed:true, unexpectedProbeReplyRejected:true, closedBootromDiscoveryStopsProbing:true, identity:mock.identity});
  console.log('USB target selection, live link details, reordering and stale capabilities passed.');
}

module.exports={fixture,run};
