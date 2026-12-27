'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const firmwareName = 'Debian-13-Firmware-K3-v1.tar.gz', desktopName = 'Debian-13-GNOME-K3-v1.tar.gz';
const firmwareURL = 'https://images.example.test/objects/firmware-payload.tar.gz';
const systemURL = 'https://images.example.test/fixture-os.tar.gz', zipURL = 'https://images.example.test/fixture-system.zip';
const k1SystemURL = 'https://images.example.test/fixture-os-k1.tar.gz';
const entries = [[firmwareName,firmwareURL],[desktopName,systemURL],['Buildroot-K3.zip',zipURL]].map(([name,url]) =>
  ({kind:'package',name,path:name,url,size:5242880}));
const extended = 'fixture-extended', legacy = 'fixture-standard';
const k1 = 'a'.repeat(24), bootGeneration = 'b'.repeat(24), loaderGeneration = 'c'.repeat(24), preparation = 'd'.repeat(24);
function fixture() {
  let finished = false, replaced = false, inventory = null, prepared = false;
  const probes = [], inventoryRequests = [], starts = [];
  const currentTarget = id => id === k1 ? {target_id:id, target_generation:prepared ? loaderGeneration : bootGeneration,
    serial:'SIM-K1', label:'K1', chip:'k1', stream_flash_extended:true,
    mode:prepared ? 'loader' : 'bootrom', present:true, usb:{port_path:[1,4]}}
    : ({target_id:id,target_generation:id+(id === extended && finished ? (replaced ? '-replaced' : '-after-read') : '-attached'),
    label:id, chip:id === extended ? 'k3' : 'k1',stream_flash_extended:id === extended,
    mode:'loader',present:true,usb:{port_path:[1,id === extended ? 2 : 3]}});
  function completeInventory(replug = false) {
    assert.ok(inventory);
    finished = true;
    inventory = {...inventory,state:'completed',result:{target_generation:currentTarget(extended).target_generation},
      flash:{...inventory.flash,storage_inventory:{storages:[{id:'nvme:0',size:8*1024**3,capacity_verified:true},
        {id:'scsi:0',size:16*1024**3,capacity_verified:true}]}}};
    replaced = replug;
  }
  function serve(req,res,url,json) {
    const route = url.pathname;
    if (req.method === 'GET') {
      if (route === '/api/flash-discover') json({available:true,targets:[extended,legacy,k1].map(currentTarget)});
      else if (route === '/api/image-catalog') json({entries});
      else if (route === '/api/tasks') json({tasks:[]});
      else if (route === '/api/flash-events') json({events:[],next_after:0});
      else if (route === '/api/task' && inventory && url.searchParams.get('id') === inventory.id) json({task:inventory});
      else return false;
      return true;
    }
    if (req.method !== 'POST' || !['/api/flash-target','/api/task-start','/api/flash-stream'].includes(route)) return false;
    let body = '';
    req.on('data',chunk => { body+=chunk; });
    req.on('end',() => {
      const request=JSON.parse(body), target=currentTarget(request.target_id);
      if (route === '/api/flash-target') probes.push(request);
      else if (route === '/api/task-start') inventoryRequests.push(request);
      else starts.push(request);
      if (![extended,legacy,k1].includes(request.target_id) || request.target_generation !== target.target_generation) {
        res.statusCode=409; return json({error:'simulated USB attachment changed'});
      }
      if (route === '/api/flash-target') {
        return json({target,capabilities:{supported:true,stream_flash_supported:true,stream_flash_extended:target.stream_flash_extended,
          ...(target.target_id === k1 ? {mode:target.mode,board_serial:target.serial,preparable:!prepared,
            stream_prepare_only:!prepared,k1_disk_write:true,stream_nor_supported:true,storage_inventory_scope:'physical'} : {}),
          nor_workspace_supported:true,storage_inventory_supported:true,chip:target.chip,
          storage_inventory_preferred:target.target_id === extended || target.target_id === k1,
          binding_revision:1,target_id:target.target_id,target_generation:target.target_generation}});
      }
      if (route === '/api/task-start' && request.kind === 'nor-backup' && request.inventory_only && request.read_system) {
        inventory={id:'fixture-read-'+inventoryRequests.length,kind:'flash',state:'running',request_id:request.request_id,
          flash:{operation:'storage-inventory',target_id:target.target_id,write_result:'not-started'},
          progress:{phase:'reading-system-layout',done:1,total:10}};
        return json({task:inventory});
      }
      if (route === '/api/flash-stream') {
        // A simulated receipt is sufficient. No worker downloads or writes an image.
        if (request.target_id === k1 && request.prepare_only) {
          prepared = true;
          return json({task:{id:preparation,kind:'flash-preview',actor:'web',state:'completed',request_id:request.request_id,
            flash_targets:[{target_id:k1,generation:bootGeneration}],board_targets:[target.serial],
            flash:{operation:'stream-prepare',bootrom_chip:'k1',bootrom_preview:true,prepared_loader_observed:true,
              prepared_k1_disk_loader:true,prepared_system_storage:'mmc:2',stream_options:{media:request.media},
              request_serial:target.serial,target_id:k1,target_generation:bootGeneration,prepared_target_generation:loaderGeneration,
              storage_inventory:{inventory_scope:'physical',read_only:true,versions_supported:false,default_storage:'',
                storages:[{id:'mmc:2',media_type:'emmc',size:32*1024**3,sector_size:512,capacity_verified:true,capacity_source:'block-count',partitions:[]}]},
              binding_revision:1,write_result:'not-started'},
            result:{ok:true,write_result:'not-started',stream_preparation:{target_id:k1,target_generation:loaderGeneration,
              serial:target.serial,binding_revision:1,source_url:request.url,source_sha256:'',system_storage:'mmc:2',
              media:request.media,verify_archive:request.verify_archive,reset_after:request.reset_after,memory_budget:1280*1024**2}}}});
        }
        return json({task:{id:'fixture-stream-'+starts.length,kind:'flash',state:'completed',
          request_id:request.request_id,flash:{operation:'stream',target_id:target.target_id}}});
      }
      res.statusCode=400;
      json({error:'unsupported fixture request'});
    });
    return true;
  }
  return {serve,completeInventory,probes,inventoryRequests,starts};
}

async function run({evaluate,rpc,out,mock,posts}) {
  const el = id => 'document.getElementById('+JSON.stringify(id)+')';
  async function wait(condition,name) {
    for(let i=0;i<100;i++) {
      if(await evaluate(condition)) return;
      await new Promise(resolve=>setTimeout(resolve,50));
    }
    throw new Error(name+' / '+await evaluate('['+
      ['fl-status','fl-fast-media-hint','is-status'].map(id=>el(id)+'.textContent').join(',')+'].join(" / ")'));
  }
  const click = id => evaluate(el(id)+'.click()');
  async function select(id,value) {
    await evaluate(`{const node=${el(id)};node.value=${JSON.stringify(value)};node.dispatchEvent(new Event('change',{bubbles:true}));}`);
  }
  async function replaceURL(text) {
    await evaluate(el('fl-fast-url')+'.focus(); '+el('fl-fast-url')+'.select()');
    await rpc('Input.insertText',{text});
    assert.equal(await evaluate(el('fl-fast-url')+'.value'),text);
  }
  const checks = () => evaluate('['+[el('fl-fast-system')+'.checked',el('fl-fast-nor')+'.checked',el('fl-fast-verify-archive')+'.checked'].join(',')+']');
  const storeRow = name => `Array.from(document.querySelectorAll('#is-list .is-row')).find(row=>row.querySelector('strong')?.textContent===${JSON.stringify(name)})`;
  async function pick(name) {
    await wait('('+storeRow(name)+')?.querySelector("button")','expected store row '+name);
    await evaluate('('+storeRow(name)+').querySelector("button").click()');
    await wait('!'+el('image-store-dialog')+'.open','close URL picker');
  }
  async function open(id) {
    await click('b-fast-flash');
    await wait(el('fl-device')+'?.options.length===4 && !'+el('fl-device')+'.disabled','discover three USB fixtures');
    await select('fl-device',id);
    const ready = id===legacy ? el('fl-fast-nor-field')+'.hidden' : '!'+el('fl-fast-nor-field')+'.hidden';
    await wait(ready+' && !'+el('fl-fast-read-disks')+'.disabled','selected executor capabilities');
  }
  const shot = async name => fs.writeFileSync(path.join(out,name+'.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await open(extended);
  assert.equal(await evaluate(el('fl-fast-tools-summary')+'.textContent'),'存储详情与手动槽位');
  await click('fl-fast-store');
  await wait('('+storeRow(desktopName)+')?.textContent.includes('+JSON.stringify('配套 Firmware · '+firmwareName)+')','store paired the system image with firmware');
  await pick(firmwareName);
  assert.equal(await evaluate(el('fl-fast-url')+'.value'),firmwareURL);
  assert.deepEqual(await checks(),[false,true,false]);
  assert.equal(await evaluate(el('fl-fast-disk-field')+'.hidden'),true);
  assert.equal(await evaluate(el('fl-fast-read-disks')+'.hidden'),false);
  assert.equal(await evaluate(el('fl-fast-read-disks')+'.disabled'),false);
  await shot('firmware-only');
  await click('fl-fast-system');
  await evaluate(el('fl-fast-url')+'.dispatchEvent(new Event("change",{bubbles:true}))');
  assert.deepEqual(await checks(),[true,true,false],'same URL keeps manual choices');
  await replaceURL(systemURL);
  assert.deepEqual(await checks(),[true,false,false],'returning from a store-labelled firmware to an OS URL restores system disk');
  const manual = el('fl-fast-manual-disks'), storage = el('fl-fast-storage');
  await evaluate(`window.fastDiskControls=['fl-fast-read-disks','fl-read-nor','fl-storage-details','fl-fast-manual-disks','fl-fast-storage']
    .map(id=>[id,document.getElementById(id)]);void 0`);
  assert.equal(await evaluate(manual+".getAttribute('aria-controls')"), 'fl-fast-storage');
  assert.equal(await evaluate(manual+".getAttribute('aria-expanded')"), 'false');
  await evaluate(el('fl-fast-disk-tools')+'.open=true');
  await evaluate(manual+'.focus()');
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r'});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
  await wait(manual+".getAttribute('aria-expanded')==='true' && !!"+storage+".querySelector('option[value=\"usb:3\"]')",
    'show manual slots from the keyboard');
  await select('fl-fast-storage','usb:3');
  assert.equal(await evaluate(storage+'.value'),'usb:3');
  await click('fl-fast-manual-disks');
  assert.equal(await evaluate(manual+".getAttribute('aria-expanded')"), 'false');
  assert.equal(await evaluate(storage+'.value'),'auto');
  assert.equal(mock.inventoryRequests.length,0,'changing potential slots does not read or prepare the board');
  await evaluate(el('fl-fast-disk-tools')+'.open=false');
  assert.equal(await evaluate(el('fl-fast-start')+'.textContent'),'准备设备并核对写入范围');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:false});
  assert.ok(await evaluate(`(()=>{const d=${el('flash-dialog')},r=d.getBoundingClientRect();
    return r.left>=0 && r.right<=innerWidth && d.scrollWidth<=d.clientWidth+1;})()`), 'preparation fits the mobile viewport');
  await shot('prepare-mobile');
  await rpc('Emulation.clearDeviceMetricsOverride');
  await evaluate(el('fl-fast-start')+'.click(); '+el('fl-fast-start')+'.click()');
  await wait(el('fl-fast-start')+'.disabled && '+el('fl-fast-read-disks')+'.disabled && !'+el('fl-fast-store')+'.disabled && !'+el('fl-fast-url')+'.disabled','editable source during inventory');
  await replaceURL('https://images.example.test/user-draft.zip');
  await click('fl-fast-verify-archive');
  await click('fl-fast-store');
  await wait('('+storeRow('Buildroot-K3.zip')+')?.querySelector("button")','open new source while inventory still active');
  assert.equal(mock.inventoryRequests.length,1);
  assert.equal(mock.inventoryRequests[0].inventory_only,true);
  assert.equal(mock.inventoryRequests[0].include_versions, undefined);
  assert.equal(mock.starts.length,0);
  mock.completeInventory();
  await wait(el('fl-fast-storage')+'.querySelector(\'option[value="scsi:0"]\')','app loaded the returned USB generation and disks');
  assert.equal(await evaluate('window.fastDiskControls.every(([id,node])=>node===document.getElementById(id))'),true);
  assert.equal(await evaluate(el('fl-fast-url')+'.value'),'https://images.example.test/user-draft.zip');
  assert.deepEqual(await checks(),[true,false,true]);
  await pick('Buildroot-K3.zip');
  await select('fl-fast-storage','scsi:0');
  await click('fl-fast-nor');
  assert.deepEqual(await checks(),[true,true,true]);
  await wait('!'+el('fl-fast-start')+'.disabled','valid combined ZIP source selected');
  assert.equal(await evaluate(el('fl-fast-disk-status')+'.textContent'),'');
  assert.equal(await evaluate(el('fl-fast-start')+'.textContent'),'确认覆盖并刷写');
  await shot('extended-ready');
  await evaluate(`window.fastSourceControls=['fl-fast-url','fl-fast-system','fl-fast-nor','fl-fast-verify-archive','fl-fast-storage']
    .map(id=>[id,document.getElementById(id)]); ${el('fl-fast-url')}.focus(); void 0`);
  await select('language-select','en');
  await select('language-select','zh-CN');
  assert.equal(await evaluate('window.fastSourceControls.every(([id,node])=>node===document.getElementById(id))'),true);
  assert.equal(await evaluate('document.activeElement==='+el('fl-fast-url')),true);
  assert.equal(await evaluate(el('fl-fast-url')+'.value'),zipURL);
  assert.equal(await evaluate(storage+'.value'),'scsi:0');
  assert.deepEqual(await checks(),[true,true,true]);
  await evaluate(`${el('fl-fast-url')}.value='https://images.example.test/unselected.zip';
    ${el('fl-fast-nor')}.checked=false; ${el('fl-fast-verify-archive')}.checked=false;
    ${storage}.value='nvme:0'; void 0`);
  await evaluate(el('fl-fast-start')+'.click(); '+el('fl-fast-start')+'.click()');
  await wait(el('flash-dialog')+'.dataset.taskState==="completed"','stream task receipt');
  const expected = {url:zipURL,system_storage:'scsi:0',media:['system','nor'],verify_archive:true,
    target_id:extended,target_generation:extended+'-after-read'};
  function checkStart(n,fields) {
    assert.equal(mock.starts.length,n);
    const sent=mock.starts[n-1];
    for(const [key,value] of Object.entries(fields)) assert.deepEqual(sent[key],value,key);
    assert.match(sent.request_id,/^[a-f0-9]{32}$/);
  }
  checkStart(1,expected);
  await click('fl-close');
  await open(legacy);
  assert.equal(await evaluate(el('fl-fast-checksum-field')+'.hidden'),true);
  await click('fl-fast-store');
  await wait(el('is-list')+'.textContent.includes('+JSON.stringify(desktopName)+')','standard helper TAR source is visible');
  assert.equal(await evaluate('!!('+storeRow(firmwareName)+') || !!('+storeRow('Buildroot-K3.zip')+')'),false);
  await click('is-close');
  await replaceURL(zipURL);
  assert.equal(await evaluate(el('fl-fast-start')+'.disabled'),true);
  await wait('!!'+el('fl-stream-use-normal')+'.offsetWidth && !'+el('fl-stream-use-normal')+'.disabled','standard download for unsupported ZIP');
  await shot('standard-download');
  await click('fl-fast-start');
  assert.equal(mock.starts.length,1);
  await replaceURL(systemURL);
  await wait('!'+el('fl-fast-start')+'.disabled','standard helper accepts system TAR');
  await shot('standard-ready');
  await evaluate(el('fl-fast-start')+'.click(); '+el('fl-fast-start')+'.click()');
  await wait(el('flash-dialog')+'.dataset.taskState==="completed"','standard stream receipt');
  checkStart(2,{url:systemURL,system_storage:'auto',media:['system'],verify_archive:false,target_id:legacy,target_generation:legacy+'-attached'});
  assert.notEqual(mock.starts[0].request_id,mock.starts[1].request_id);

  await click('fl-close');
  await open(extended);
  const probesBeforeReplacement = mock.probes.length;
  await evaluate(el('fl-fast-disk-tools')+'.open=true');
  await click('fl-fast-read-versions');
  await click('fl-fast-read-disks');
  await wait(el('fl-fast-read-disks')+'.disabled && '+el('flash-dialog')+'.dataset.taskState==="running"', 'second inventory in flight');
  assert.equal(mock.inventoryRequests.length,2);
  assert.equal(mock.inventoryRequests[1].include_versions,true);
  assert.equal(mock.inventoryRequests[1].target_generation,extended+'-after-read');
  mock.completeInventory(true);
  await wait(el('fl-status')+'.textContent.includes("读取后 USB 连接已变化")','refuse a read receipt from a replaced attachment');
  assert.equal(await evaluate(storage+`.querySelector('[value="scsi:0"]') === null`),true);
  assert.equal(mock.probes.length,probesBeforeReplacement,'no probe against the replacement');
  assert.equal(mock.starts.length,2,'no implicit stream dispatch');
  await shot('replaced-attachment-refused');

  await click('fl-close');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1360,height:920,deviceScaleFactor:1,mobile:false});
  await open(k1);
  assert.equal(await evaluate(el('fl-fast-tools-summary')+'.textContent'),'存储详情');
  await replaceURL('https://images.example.test/Debian-13-Firmware-K1-v1.tar.gz');
  assert.deepEqual((await checks()).slice(0,2),[false,true]);
  assert.equal(await evaluate(el('fl-fast-start')+'.disabled'),false);
  await replaceURL(k1SystemURL);
  assert.deepEqual((await checks()).slice(0,2),[true,false]);
  await click('fl-fast-nor');
  await wait(el('fl-fast-start')+'.textContent==="准备刷机环境" && !'+el('fl-fast-start')+'.disabled','K1 preparation');
  assert.equal(await evaluate(el('fl-fast-manual-disks')+'.hidden'),true);
  await click('fl-fast-start');
  await wait(el('fl-fast-start')+'.textContent==="确认覆盖并刷写" && !'+el('fl-fast-start')+'.disabled','K1 confirmation');
  checkStart(3,{target_id:k1,target_generation:bootGeneration,prepare_only:true,url:k1SystemURL,system_storage:'auto',media:['system','nor']});
  assert.equal(mock.inventoryRequests.length,2,'no separate read before preparation');
  assert.match(await evaluate(el('fl-board')+'.textContent'), /loader/);
  assert.doesNotMatch(await evaluate(el('fl-usb-hint')+'.textContent'), /BootROM/);
  assert.match(await evaluate(el('fl-device')+'.selectedOptions[0].textContent'), /loader/);
  assert.equal(await evaluate(el('fl-system-parts')+'.getClientRects().length > 0 && '+el('fl-system-parts')+'.innerText.includes("mmc:2")'),true);
  assert.equal(await evaluate(storage+'.disabled && '+storage+'.value==="mmc:2" && '+storage+'.innerText.includes("mmc:2")'),true);
  assert.equal(await evaluate(el('fl-fast-nor-field')+'.hidden'),false);
  assert.deepEqual((await checks()).slice(0,2),[true,true]);
  assert.equal(await evaluate(el('fl-fast-nor')+'.disabled'),true);
  assert.equal(await evaluate(el('fl-fast-url')+'.disabled && '+el('fl-fast-url')+'.value'),k1SystemURL);
  await shot('k1-review-before-write');
  await click('fl-fast-start');
  await wait(el('flash-dialog')+'.dataset.taskState==="completed" && '+el('fl-task-id')+'.textContent.includes("fixture-stream-4")','K1 simulated write');
  checkStart(4,{target_id:k1,target_generation:loaderGeneration,serial:'SIM-K1',prepared_stream_from:preparation,
    url:k1SystemURL,system_storage:'mmc:2',media:['system','nor']});
  await rpc('Emulation.clearDeviceMetricsOverride');
  assert.notEqual(mock.starts[2].request_id,mock.starts[3].request_id);

  assert.deepEqual(posts,[]);
  const receipt={browser:(await rpc('Browser.getVersion')).product,probes:mock.probes,reads:mock.inventoryRequests,streams:mock.starts,
    keyboardManualSlots:true,stableStorageControls:true,stableSourceControls:true,submittedEnteredDraft:true,
    replacedAttachmentRefused:true,otherPosts:posts};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipt,null,2)+'\n');
  console.log('Fast source: stable controls, read recovery, stale attachment refusal and both executor profiles passed.');
}
module.exports={fixture,run};
