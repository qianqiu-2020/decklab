'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const duplicate = 'BOARD-SAMPLE-01', replacement = 'BOARD-SAMPLE-02';
const left = 'usb-left', right = 'usb-right';

function fixture() {
  const targets = [left, right].map((id, i) => ({target_id:id, target_generation:'attached-' + i,
    eeprom_identity_supported:true, chip:'k3', label:id, mode:'loader', present:true,
    usb:{port_path:[1, 4 + i]}, serial:duplicate, mac:'02:00:00:00:00:0' + (4 + i)}));
  const reads = new Map(), requests = [], jobs = new Map();
  let prepared = null, readsOfPreparedTask = 0;
  function startPreparation() {
    const target = targets[1];
    const disks = ['scsi:0', 'nvme:0'].map(id => ({id, size:8*1024**3, capacity_verified:true, partitions:[]}));
    prepared = {id:'mock-prepared', kind:'flash', state:'running', progress:{phase:'awaiting-selection'},
      flash_targets:[{target_id:target.target_id, generation:target.target_generation}],
      flash:{operation:'nor-workspace', write_result:'not-started', request_serial:target.serial,
        resolved_serial:target.serial, storage_inventory:{priority_source:'eeprom:UFS', boot_priority_editable:true, storages:disks},
        inspection:{layout_digest:'mock-layout', storages:[{id:'active', size:8388608, partitions:[]}]}}};
  }
  function serve(req, res, url, json) {
    const route = url.pathname;
    if(req.method === 'GET') {
      if(route === '/api/flash-discover') json({available:true, targets});
      else if(route === '/api/tasks') json({tasks:prepared && url.searchParams.get('target_id')===right ? [prepared] : []});
      else if(route === '/api/task' && prepared?.id === url.searchParams.get('id')) { readsOfPreparedTask++; json({task:prepared}); }
      else if(route === '/api/task' && jobs.has(url.searchParams.get('id'))) json({task:jobs.get(url.searchParams.get('id'))});
      else if(route === '/api/flash-events') json({events:[], next_after:0});
      else if(route === '/api/flash-capabilities') json({supported:true, nor_workspace_supported:true, eeprom_identity_supported:true});
      else return false;
      return true;
    }
    if(req.method !== 'POST' || !['/api/flash-target','/api/flash-selection','/api/control-slots'].includes(route)) return false;
    let body = '';
    req.on('data', part => { body += part; });
    req.on('end', () => {
      const value = JSON.parse(body);
      if (route === '/api/control-slots') {
        assert.deepEqual(value, {action:'list'});
        return json({revision:'fixture', connections:[], controllers:[], boards:[], bindings:[], serial_bindings:[], serial_controllers:[]});
      }
      const target = targets.find(x => x.target_id === value.target_id);
      requests.push({...value,route});
      const conflict = msg => { res.statusCode = 409; return json({error:msg}); };
      if(!target || value.target_generation !== target.target_generation) return conflict('attachment changed');
      if(route === '/api/flash-selection') {
        if(!prepared || target.target_id !== right || value.id !== prepared.id || value.action !== 'boot-priority' ||
          value.expected !== prepared.flash.storage_inventory.priority_source.slice(7)) return conflict('wrong boot selection scope');
        prepared.flash.storage_inventory.priority_source = 'eeprom:' + value.value;
        prepared.flash.boot_priority_change = {state:'completed', verify_result:'verified'};
        return json({task:prepared});
      }
      if(!value.action) {
        // Simulate ambiguous identification. The recovery editor must still address the physical USB endpoint.
        if(target.serial === duplicate) return conflict('conflicting USB board identity');
        return json({target, capabilities:{supported:true, eeprom_identity_supported:true}});
      }
      if(!value.request_id || 'serial' in value || 'key' in value) return conflict('physical target required');
      const id = value.action + '-' + requests.length;
      if(value.action === 'eeprom-read') reads.set(target.target_id, {id, generation:target.target_generation});
      else if(value.action === 'eeprom-save') {
        const expected = reads.get(target.target_id);
        if(!expected || expected.id !== value.read_id || expected.generation !== target.target_generation ||
          !['serial','mac'].includes(value.field)) return conflict('current read receipt required');
        target[value.field] = value.field === 'mac' ? value.value.toLowerCase() : value.value;
        target.target_generation = 'generation-' + requests.length;
        reads.delete(target.target_id);
      } else return conflict('unknown operation');
      const result = {operation:value.action, target_id:target.target_id, target_generation:target.target_generation,
        usb:target.usb, serial:target.serial, mac:target.mac, digest:'1'.repeat(64)};
      if(value.action === 'eeprom-save') result.verify_result = 'verified';
      else result.priority_source = 'eeprom:UFS';
      const job = {id, kind:'flash-inspect', state:'completed', result};
      jobs.set(id, job);
      json({task:job});
    });
    return true;
  }
  return {serve, targets, requests, jobs, startPreparation, get polls() { return readsOfPreparedTask; }};
}

async function run({evaluate,rpc,ws,out,mock,posts}) {
  const el = id => 'document.getElementById(' + JSON.stringify(id) + ')';
  const click = id => evaluate(el(id) + '.click()');
  const prop = (id,p) => evaluate(el(id) + '.' + p);
  async function wait(condition, description) {
    for(let i=0;i<120;i++) {
      if(await evaluate(condition)) return;
      await new Promise(resolve => setTimeout(resolve,50));
    }
    throw new Error(description+' / '+await evaluate("['fl-status','fl-identity-status','fl-boot-status'].map(id=>document.getElementById(id).textContent).join(' / ')"));
  }
  async function select(id,value) {
    await evaluate(`{const element=${el(id)};element.value=${JSON.stringify(value)};element.dispatchEvent(new Event('change',{bubbles:true}));}`);
    assert.equal(await prop(id,'value'),value);
  }
  async function type(text) {
    await evaluate(el('fl-identity-value')+'.focus(); '+el('fl-identity-value')+'.select()');
    await rpc('Input.insertText',{text});
  }
  const shot = async name => fs.writeFileSync(path.join(out,name+'.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  const actions = type => mock.requests.filter(x => x.action===type);
  const prompts = [];
  async function confirmSave(accept, expected) {
    let timeout, listener;
    const handled = new Promise((resolve,reject) => {
      listener = async event => {
        const message = JSON.parse(event.data);
        if(message.method !== 'Page.javascriptDialogOpening') return;
        try {
          prompts.push({accept,message:message.params.message});
          await rpc('Page.handleJavaScriptDialog',{accept});
          assert.equal(message.params.type,'confirm');
          assert.match(message.params.message,expected);
          resolve();
        } catch(error) { reject(error); }
      };
      ws.addEventListener('message',listener);
      timeout = setTimeout(() => reject(new Error('missing native EEPROM confirmation')),4000);
    });
    try { await Promise.all([handled,click('fl-identity-save')]); }
    finally { clearTimeout(timeout); ws.removeEventListener('message',listener); }
  }
  async function pick(id) {
    await select('fl-device',id);
    await wait(el('fl-identity-location')+'.textContent.includes('+JSON.stringify(id===left?'1.4':'1.5')+') && !'+el('fl-identity-read')+'.disabled','USB identity editor active');
  }
  async function read(serial,mac) {
    await click('fl-identity-read');
    await wait('!'+el('fl-identity-editor')+'.hidden && '+el('fl-identity-current')+'.textContent.includes('+JSON.stringify(mac)+')','current EEPROM read');
    assert.ok((await prop('fl-identity-current','textContent')).includes(serial));
    assert.match(await prop('fl-identity-current','textContent'),/NOR 第二级启动介质.*UFS/);
  }
  await click('b-flash-discover');
  await wait(el('flash-dialog')+'.open && '+el('fl-device')+'.options.length===3','normal workbench with two matching serial numbers');
  assert.equal(await prop('fl-mode','value'),'full');
  await pick(left);
  await evaluate(el('fl-identity')+".querySelector('summary').click()");
  await read(duplicate,'02:00:00:00:00:04');
  const dimensions = await evaluate('({width:innerWidth,height:innerHeight})');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:false});
  await evaluate(el('fl-identity-current')+'.scrollIntoView({block:"center"})');
  await wait(`(() => {
    const row = ${el('fl-identity-current')};
    return row.children.length === 3 && [...row.children].every(part => {
      const r = part.getBoundingClientRect();
      return r.width && r.left >= 0 && r.right <= innerWidth && r.top >= 0 && r.bottom <= innerHeight;
    });
  })()`, 'SN, MAC and NOR medium in the narrow identity view');
  await shot('usb-identity-narrow');
  await rpc('Emulation.setDeviceMetricsOverride',{...dimensions,deviceScaleFactor:1,mobile:false});
  await pick(right);
  assert.equal(await prop('fl-identity-current','textContent'),'');
  assert.equal(await prop('fl-identity-editor','hidden'),true);
  assert.equal(await prop('fl-identity-save','disabled'),true);
  await read(duplicate,'02:00:00:00:00:05');
  await type(duplicate);
  assert.equal(await prop('fl-identity-save','disabled'),true);
  await select('fl-identity-field','mac');
  const newMAC = '02:AA:BB:CC:DD:05';
  await type(newMAC);
  assert.equal(await prop('fl-identity-save','disabled'),false);
  await shot('usb-mac-draft');
  await confirmSave(false,/1\.5[\s\S]*02:00:00:00:00:05 → 02:AA:BB:CC:DD:05/);
  assert.equal(actions('eeprom-save').length,0);
  assert.equal(await prop('fl-identity-value','value'),newMAC);
  await confirmSave(true,/1\.5[\s\S]*02:00:00:00:00:05 → 02:AA:BB:CC:DD:05/);
  await wait(el('fl-identity-status')+".textContent.includes('已回读校验')",'MAC verification');
  assert.equal(await prop('fl-identity-editor','hidden'),true);
  await read(duplicate,newMAC.toLowerCase());
  await select('fl-identity-field','serial');
  await type(replacement);
  await confirmSave(true,/1\.5[\s\S]*BOARD-SAMPLE-01 → BOARD-SAMPLE-02/);
  await wait(el('fl-identity-status')+".textContent.includes('已回读校验')",'serial verification');
  await read(replacement,newMAC.toLowerCase());
  await shot('usb-identity-readback');
  assert.deepEqual(mock.targets.map(t=>[t.serial,t.mac]),[[duplicate,'02:00:00:00:00:04'],[replacement,newMAC.toLowerCase()]]);
  const identity = mock.requests.filter(x=>x.action?.startsWith('eeprom-'));
  assert.deepEqual(identity.map(x=>[x.target_id,x.action]),[[left,'eeprom-read'],[right,'eeprom-read'],[right,'eeprom-save'],
    [right,'eeprom-read'],[right,'eeprom-save'],[right,'eeprom-read']]);
  assert.equal(new Set(identity.map(x=>x.request_id)).size,identity.length);
  for(const save of actions('eeprom-save')) {
    const readJob = mock.jobs.get(save.read_id);
    assert.equal(readJob.result.operation,'eeprom-read');
    assert.equal(save.target_generation,readJob.result.target_generation);
    assert.equal(save.target_id,readJob.result.target_id);
    assert.equal('serial' in save || 'key' in save,false);
  }
  // Reload the board picker so the prepared task is restored with the current USB generation.
  await click('fl-close'); mock.startPreparation();
  await click('b-flash-discover');
  await wait(el('flash-dialog')+'.open && '+el('fl-device')+'.options.length===3','reopen normal workbench');
  if((await prop('fl-device','value'))!==right) await select('fl-device',right);
  await wait('!'+el('fl-boot-config')+'.hidden && !'+el('fl-boot-priority')+'.disabled','EEPROM boot medium');
  for(const id of ['fl-storage-details','fl-boot-config'])
    await evaluate(`if(!${el(id)}.open)${el(id)}.querySelector('summary').click()`);
  assert.equal(await prop('fl-boot-priority','value'),'UFS');
  assert.equal(await prop('fl-boot-save','disabled'),true);
  assert.ok((await prop('fl-eeprom-identity','textContent')).includes(replacement));
  await select('fl-boot-priority','SSD');
  const oldPolls = mock.polls;
  for(let i=0;i<60 && mock.polls===oldPolls;i++) await new Promise(resolve=>setTimeout(resolve,50));
  assert.ok(mock.polls>oldPolls,'a task polling refresh occurred after selecting SSD');
  await evaluate('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)))');
  assert.equal(await prop('fl-boot-priority','value'),'SSD');
  assert.equal(await prop('fl-boot-save','disabled'),false);
  await evaluate(el('fl-boot-save')+'.click(); '+el('fl-boot-save')+'.click()');
  await wait(el('fl-boot-status')+".textContent.includes('已回读校验')",'boot EEPROM verified');
  assert.equal(await prop('fl-boot-save','disabled'),true);
  assert.equal(await prop('fl-boot-priority','value'),'SSD');
  assert.equal(await evaluate("document.querySelectorAll('#fl-partitions input:checked').length"),0);
  await shot('boot-readback');
  const [priority] = actions('boot-priority');
  assert.equal(actions('boot-priority').length,1);
  assert.deepEqual([priority.id,priority.target_id,priority.target_generation,priority.expected,priority.value],
    ['mock-prepared',right,mock.targets[1].target_generation,'UFS','SSD']);
  assert.ok(priority.request_id);
  assert.equal('selections' in priority,false);
  assert.deepEqual(posts,[]);
  const receipt = {browser:(await rpc('Browser.getVersion')).product,requests:mock.requests,jobs:[...mock.jobs.values()],confirmations:prompts,
    finalIdentities:mock.targets,polls:mock.polls,otherPosts:posts};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipt,null,2)+'\n');
  console.log('Physical USB identity and EEPROM priority verified with two simulated boards.');
}
module.exports={fixture,run};
