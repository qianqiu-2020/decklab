'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const tableName='partition_8M.json';
const unavailableTable='partition_4M.json', diagnostic='123456abcdef';
const images=['Fixture-OS-K3.zip','Fixture-Firmware-K3.zip','Legacy-Firmware-K3.zip','Alternate-OS-K3.zip','Copy-K3.zip']
  .map((name,index)=>({name,id:'abcde'[index].repeat(24),sha256:'abcda'[index].repeat(64),size:2**20,state:'ready'}));
const [system,firmware,withoutEC,alternate,duplicate]=images;

function preparation(image) {
  const systemImage=[system.id,alternate.id,duplicate.id].includes(image.id);
  const bootinfo={name:'bootinfo',payload:'factory/bootinfo_spinor.bin',available:true,offset:0,size:16384};
  const nor={name:tableName,format:'mtd',selected:!systemImage,partitions:[bootinfo]};
  const catalog=systemImage?[{name:'partition_universal.json',format:'gpt',selected:true,
    partitions:[{name:'rootfs',payload:'rootfs.ext4',offset:1048576,size:2097152,available:true}]},nor,
    {...nor,name:unavailableTable},
    {...nor,name:'partition_nand.json',partitions:[{...bootinfo,payload:'factory/bootinfo_spinand.bin'}]},
    {...nor,name:'partition_missing.json',partitions:[{...bootinfo,available:false}]}]:[nor];
  const ec=[system.id,firmware.id].includes(image.id)?{member:'factory/ec.bin',size:8192,
    sha256:'9'.repeat(64),version_text:systemImage?'EC OS v1':'EC companion v2'}:null;
  return {id:'prepare-'+image.id,kind:'image-prepare',state:'completed',
    result:{preparation:{layout_version:2,catalogue:catalog,...(ec?{ec}:{})}}};
}
function fixture() {
  const target={target_id:'fixture-port',target_generation:'generation-a',serial:'FIXTURE-A',label:'Mock loader',
    mode:'loader',chip:'k3',present:true,usb:{port_path:[1,5]}};
  const preparations=[],plans=[],probes=[],reads=[];
  function capabilities() {
    const preparable=target.mode==='bootrom';
    return {supported:true,preparable,can_prepare_from_image:preparable,can_upload:true,
      image_preparation_supported:true,chip:'k3',target_id:target.target_id,target_generation:target.target_generation,
      binding_revision:1,modes:['full','partitions'],storages:[],artifacts:images,
      ...(!preparable?{storage_inventory_preferred:true,storage_inventory_supported:true,
        eeprom_identity_supported:true,nor_workspace_supported:true}:{}),
      loader_sources:!preparable?[]:target.serial==='FIXTURE-B'?['builtin','image']:['builtin']};
  }
  function serve(req,res,url,json) {
    const route=url.pathname;
    if (req.method==='GET') {
      if (route==='/api/flash-discover') json({targets:[target],available:true});
      else if (route==='/api/flash-capabilities') json(capabilities());
      else if (route==='/api/flash-events') json({events:[],next_after:0});
      else if (route==='/api/tasks') json({tasks:[]});
      else if (route==='/api/image-library') json({artifacts:images,tasks:[]});
      else if (route==='/api/task') {res.statusCode=404;json({error:'No prior fixture task'});}
      else return false;
      return true;
    }
    if (req.method!=='POST'||!['/api/flash-target','/api/flash-plan','/api/image-prepare','/api/task-start'].includes(route)) return false;
    let raw='';
    req.on('data',chunk=>{raw+=chunk;});
    req.on('end',()=>{
      const body=JSON.parse(raw);
      if (route==='/api/image-prepare') {
        const image=images.find(item=>item.id===body.id);
        if (!image) {res.statusCode=404;json({error:'Unknown fixture image'});return;}
        preparations.push(body.id);json({task:preparation(image)});return;
      }
      if (body.target_id!==target.target_id || body.target_generation!==target.target_generation) {
        res.statusCode=409;json({error:'Fixture attachment changed'});return;
      }
      if (route==='/api/flash-target') {
        probes.push(body);
        json({target,capabilities:capabilities()});return;
      }
      if (route==='/api/task-start') {
        assert.equal(body.kind,'nor-backup');
        assert.equal(body.inventory_only,true);
        assert.equal(body.include_versions,undefined);
        reads.push(body);
        json({task:{id:'5'.repeat(24),state:'completed',kind:'flash',request_id:body.request_id,
          result:{target_generation:target.target_generation},flash:{operation:'storage-inventory',
            request_serial:target.serial,target_id:target.target_id,storage_inventory:{read_only:true,
              priority_source:'eeprom:SSD',default_storage:'nvme:0',storages:[
                {id:'scsi:0',capacity_verified:true,size:128e9},{id:'nvme:0',capacity_verified:true,size:500e9}
              ]}}}});return;
      }
      plans.push(body);
      if (body.firmware_table===unavailableTable) {
        json({task:{id:plans.length.toString(16).padStart(24,'0'),kind:'flash-preview',state:'failed',request_id:body.request_id,
          error:'flashing executor reported failure（诊断 '+diagnostic+'）',
          flash:{target_id:target.target_id,request_serial:target.serial,error_code:'nor-storage-unavailable'}}});
        return;
      }
      const preparing=target.mode==='bootrom' && body.mode==='partitions';
      const os={component:'OS',storage:'active',kind:'partition'};
      const writes=preparing?[]:[{...os,kind:'layout',target:'gpt'},
        {...os,partition:'ESP',offset:12*2**20,size:256*2**20,capacity:256*2**20},
        {...os,partition:'bootfs',offset:268*2**20,size:256*2**20,capacity:256*2**20},
        {...os,partition:'rootfs',offset:524*2**20,size:2**30,capacity:-1}];
      if (!preparing && (body.firmware_table || body.firmware_artifact_id))
        writes.push({component:'Firmware',storage:'nor',partition:'bootinfo',size:16384,offset:0});
      json({plan:{id:'plan-'+plans.length,ready:!preparing,requires_prepare:preparing,mode:body.mode,
        target_storage:body.target_storage,physical_storage:body.target_storage,
        payload_metadata:preparing?[]:[
          {storage:'active',partition:'ESP',content:{filesystem:{type:'fat16',label:'ESP',empty:true}}},
          {storage:'active',partition:'bootfs',content:{version:'Linux 6.18.9-generic #5.4.3.2',kernels:[{release:'6.18.9-generic',build:'#5.4.3.2',build_info:'SMP PREEMPT_DYNAMIC Tue Jan  2 09:00:00 UTC 2024'}]}},
          {storage:'active',partition:'rootfs',content:{version:'OS fixture 1.0'}}],
        binding_revision:1,loader_source:body.loader_source,writes,write_layout:!preparing}});
    });
    return true;
  }
  return {serve,target,plans,preparations,probes,reads,
    reconnect(serial){target.serial=serial;target.target_generation=serial==='FIXTURE-B'?'generation-b':'generation-c';
      target.mode='bootrom';target.label='Mock BootROM';}
  };
}

async function run({evaluate,rpc,out,mock,posts}) {
  const el=id=>'document.getElementById('+JSON.stringify(id)+')';
  const click=id=>evaluate(el(id)+'.click()');
  const change=(id,value)=>evaluate(`{const input=${el(id)};input.value=${JSON.stringify(value)};input.dispatchEvent(new Event('change',{bubbles:true}));}`);
  const waitPaint=()=>evaluate('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
  const state=()=>evaluate(`(() => {
    const $=id=>document.getElementById(id);
    return {stage:$('flash-dialog').dataset.stage,source:$('fl-artifact').value,firmware:$('fl-firmware').value,
      loaders:Array.from($('fl-loader-source').options,o=>[o.value,o.disabled]),loader:$('fl-loader-source').value,
      availableEC:!$('fl-ec-field').hidden,checked:$('fl-write-ec').checked,ecLabel:$('fl-ec-label').textContent,
      options:Array.from($('fl-firmware').options,o=>o.value),startDisabled:$('fl-start').disabled,
      board:$('fl-board').textContent,status:$('fl-status').textContent,pickerStatus:$('is-status').textContent};
  })()`);
  const browser=(await rpc('Browser.getVersion')).product,frames=[];
  const persist=extra=>fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({browser,frames,
    preparations:mock.preparations,plans:mock.plans,probes:mock.probes,reads:mock.reads,otherPosts:posts,...extra},null,2)+'\n');
  async function until(fn,label){
    for(let n=0;n<140;n++){if(await fn())return;await new Promise(resolve=>setTimeout(resolve,55));}
    const last=await state();persist({failed:label,last});throw new Error(label+' '+JSON.stringify(last));
  }
  const wait=(expr,label)=>until(()=>evaluate(expr),label||expr);
  async function frame(name){
    const {data}=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(data,'base64'));
    frames.push({name,...await state()});persist({});
  }
  async function preview(){
    await wait('!'+el('fl-plan')+'.hidden && !'+el('fl-plan')+'.disabled','can preview chosen combination');
    const count=mock.plans.length;
    await click('fl-plan');
    await until(()=>mock.plans.length===count+1,'one preview submitted');
    await wait(el('flash-dialog')+'.dataset.stage==="review"','returned preparation preview');
    return mock.plans[count];
  }
  const useFor=image=>'Array.from(document.querySelectorAll("#is-list .is-row")).find(r=>r.querySelector("strong")?.textContent==='
    +JSON.stringify(image.name)+')?.querySelector("button")';
  async function openLibrary(image) {
    await click('fl-firmware-choose');
    await wait(el('image-store-dialog')+'.open && ('+useFor(image)+')?.textContent==="使用"','cached companion picker ready');
  }
  async function focusAcrossUpdate(id) {
    await evaluate(el(id)+'.focus();window.__chosenControl='+el(id)+';void 0');
    await change('language-select','en');await change('language-select','zh-CN');await waitPaint();
    assert.equal(await evaluate('window.__chosenControl==='+el(id)+' && document.activeElement===window.__chosenControl'),true,id+' retains focus after re-render');
  }
  if (await evaluate("!!document.getElementById('b-home-flash-menu')")) await click('b-home-flash-menu');
  await click('b-flash-discover');
  await wait(el('fl-device')+'?.value==="fixture-port" && !'+el('fl-device')+'.disabled');
  await wait('!'+el('fl-identity')+'.hidden','K3 board tools ready');
  await evaluate(el('fl-identity')+'.open=true');
  await change('fl-artifact',system.id);
  const embedded='table:'+tableName, unavailable='table:'+unavailableTable;
  await until(async()=>(await state()).options.includes(embedded),'prepared OS exposes SPI NOR table');
  assert.deepEqual((await state()).options.filter(x=>x.startsWith('table:')),[embedded,unavailable],'NAND and missing payload tables are excluded');
  assert.ok(await evaluate(`${el('fl-firmware')}.querySelector('option[value="${duplicate.id}"]').disabled`));
  await openLibrary(duplicate);await evaluate('('+useFor(duplicate)+').click()');
  await wait(el('fl-firmware-status')+'.textContent.includes("同一份文件")','duplicate upload identified');
  assert.equal((await state()).firmware,duplicate.id,'do not silently drop the companion');
  assert.ok(!mock.preparations.includes(duplicate.id),'the duplicate does not need re-extraction');
  assert.ok(await evaluate(el('fl-plan')+'.disabled'));
  await frame('duplicate-upload');
  await change('fl-firmware',alternate.id);
  await wait(el('fl-firmware-status')+'.textContent.includes("系统盘分区表")','second OS blocked');
  assert.ok(await evaluate(el('fl-plan')+'.disabled'));
  assert.equal(mock.plans.length,0);
  await change('fl-firmware',embedded);
  await until(async()=>{const v=await state();return v.availableEC && v.checked && v.ecLabel.includes('EC OS v1');},'OS EC version visible');
  await click('fl-write-ec');
  await focusAcrossUpdate('fl-firmware');
  let view=await state();
  assert.equal(view.firmware,embedded);assert.equal(view.checked,false);assert.equal(await evaluate(el('fl-loader-field')+'.hidden'),true);
  await frame('01-embedded-nor-and-ec-opt-out');
  assert.equal(mock.reads.length,0,'identity editor should pause background inventory');
  const embeddedPlan=await preview();
  assert.equal(mock.reads.length,1);
  assert.equal(embeddedPlan.target_storage,'nvme:0');
  const review=await evaluate(el('fl-preview')+'.innerText');
  assert.match(review,/nvme:0.*按启动介质匹配/);
  assert.match(review,/ESP 为空/);
  assert.match(review,/Linux 6\.18\.9-generic #5\.4\.3\.2/);
  assert.match(review,/scsi:0\s*本次保留/);
  await frame('01-ssd-preview');
  const details = el('fl-preview')+'.querySelector(".fl-write-content").closest("details")';
  await evaluate(details+'.open=true');
  const bootRow = 'Array.from('+details+'.querySelectorAll(".fl-write-content")).find(row=>row.textContent.includes("PREEMPT_DYNAMIC"))';
  await wait(bootRow+'?.getClientRects().length > 0','kernel build details visible');
  await evaluate(bootRow+'.scrollIntoView({block:"center"})');
  const bootFacts = await evaluate(bootRow+'.innerText');
  assert.match(bootFacts,/Linux 6\.18\.9-generic #5\.4\.3\.2/);
  assert.match(bootFacts,/SMP PREEMPT_DYNAMIC Tue Jan +2 09:00:00 UTC 2024/);
  await frame('01-boot-details');
  await evaluate(details+'.open=false');
  assert.equal(embeddedPlan.artifact_id,system.id);assert.equal(embeddedPlan.firmware_table,tableName);
  assert.equal(Object.hasOwn(embeddedPlan,'firmware_artifact_id'),false);
  assert.equal(embeddedPlan.skip_ec,true);assert.equal(Object.hasOwn(embeddedPlan,'loader_source'),false);
  await click('fl-edit');
  await openLibrary(firmware);await evaluate('('+useFor(firmware)+').click()');
  await until(async()=>{const s=await state();return s.firmware===firmware.id && s.availableEC && s.checked && s.ecLabel.includes('EC companion v2');},
    'changing firmware updates EC source and resets opt-in');
  assert.equal((await state()).startDisabled,true);
  const companionPlan=await preview();
  assert.equal(mock.reads.length,1,'reuse the same verified attachment');
  assert.equal(companionPlan.target_storage,'nvme:0');
  assert.equal(companionPlan.firmware_artifact_id,firmware.id);assert.equal(companionPlan.artifact_id,system.id);
  assert.equal(Object.hasOwn(companionPlan,'firmware_table'),false);assert.equal(Object.hasOwn(companionPlan,'skip_ec'),false);
  await frame('02-companion-firmware-preview');
  await click('fl-edit');await change('fl-firmware',withoutEC.id);
  await until(async()=>{const s=await state();return !s.availableEC && s.firmware===withoutEC.id
    && mock.preparations.includes(withoutEC.id);},'EC absent in selected companion');
  const litePlan=await preview();
  assert.equal(litePlan.firmware_artifact_id,withoutEC.id);assert.equal(Object.hasOwn(litePlan,'skip_ec'),false);
  await click('fl-edit');await frame('03-firmware-without-ec');

  // Keep the selected disk and firmware when NOR cannot be verified. Only
  // the user's explicit system-only choice may produce a disk-only plan.
  await change('fl-target-storage','scsi:0');
  await change('fl-firmware',unavailable);
  await until(async()=>{const s=await state();return s.availableEC && s.checked && s.firmware===unavailable;},'embedded EC selected');
  const beforeFailure=mock.plans.length;
  await click('fl-plan');
  await until(async()=>(await state()).status.includes(diagnostic),'NOR failure shows original diagnostic');
  const failed=mock.plans[beforeFailure];
  assert.equal(failed.target_storage,'scsi:0');assert.equal(failed.firmware_table,unavailableTable);
  assert.equal(failed.artifact_id,system.id);assert.equal(failed.skip_ec,undefined);
  assert.equal(failed.mode,'full');assert.equal(failed.target_generation,mock.target.target_generation);
  view=await state();
  assert.equal(view.stage,'setup');assert.equal(view.startDisabled,true);
  assert.equal(view.firmware,unavailable);assert.ok(view.availableEC && view.checked);
  assert.equal(await evaluate(el('fl-target-storage')+'.value'),'scsi:0');
  await frame('03-nor-unavailable');
  assert.match(view.status,/无法核实.*NOR/);assert.match(view.status,/仅刷系统盘/);
  assert.doesNotMatch(view.status,/flashing executor reported failure/);
  assert.equal(mock.plans.length,beforeFailure+1,'no automatic retry or fallback');
  await change('fl-firmware','');
  const osOnly=await preview();
  assert.equal(osOnly.target_storage,'scsi:0');assert.equal(osOnly.artifact_id,system.id);
  assert.equal(osOnly.firmware_table,undefined);assert.equal(osOnly.firmware_artifact_id,undefined);
  assert.match(await evaluate(el('fl-preview')+'.innerText'),/scsi:0/);
  assert.doesNotMatch(await evaluate(el('fl-preview')+'.textContent'),/bootinfo/);
  await click('fl-edit');await change('fl-firmware',unavailable);
  view=await state();
  assert.equal(view.firmware,unavailable);assert.equal(view.stage,'setup');
  assert.equal(view.startDisabled,true,'the system-only plan cannot authorize firmware');
  assert.equal(mock.plans.length,beforeFailure+2);
  await click('fl-plan');
  await until(async()=>mock.plans.length===beforeFailure+3 && (await state()).status.includes(diagnostic),'fresh firmware preview after OS-only review');
  const retried=mock.plans.at(-1);
  assert.equal(retried.firmware_table,unavailableTable);assert.equal(retried.target_storage,'scsi:0');
  assert.equal(retried.skip_ec,undefined);
  assert.equal(new Set([failed,osOnly,retried].map(body=>body.request_id)).size,3);
  assert.equal((await state()).startDisabled,true);

  // Simulate return from a local file picker that was opened for a previous source.
  await evaluate(`${el('fl-firmware-file')}.addEventListener('click',e=>e.preventDefault(),{once:true});${el('fl-firmware-local')}.click();`);
  await change('fl-artifact',alternate.id);
  await until(async()=>(await state()).source===alternate.id && mock.preparations.includes(alternate.id),'new source prepared');
  const beforeFile=await state();
  await evaluate(`{const input=${el('fl-firmware-file')}, data=new DataTransfer();
    data.items.add(new File(['mock firmware'],'stale-firmware.zip'));input.files=data.files;input.dispatchEvent(new Event('change',{bubbles:true}));}`);
  await wait(el('fl-status')+'.textContent.includes("已变化")','late native file choice rejects replaced main image');
  assert.equal((await state()).source,alternate.id);assert.equal((await state()).firmware,beforeFile.firmware);
  await frame('04-local-picker-rejected-after-source-change');

  await openLibrary(firmware);mock.reconnect('FIXTURE-B');
  await until(()=>mock.probes.at(-1)?.target_generation===mock.target.target_generation,'enumerated replacement board');
  await wait(el('fl-board')+'.textContent.includes("FIXTURE-B") && !'+el('fl-device')+'.disabled');
  const replacement=await state();
  await evaluate('('+useFor(firmware)+').click()');
  await wait(el('is-status')+'.textContent.includes("已变化")','late library selection rejects replaced board');
  await click('is-close');
  view=await state();
  assert.equal(view.source,replacement.source);assert.equal(view.firmware,replacement.firmware);
  assert.equal(view.startDisabled,true);
  await frame('05-library-rejected-after-board-change');
  await change('fl-mode','partitions');
  await wait('!'+el('fl-loader-field')+'.hidden && !'+el('fl-loader-source')+'.disabled');
  await change('fl-loader-source','image');await focusAcrossUpdate('fl-loader-source');
  assert.deepEqual((await state()).loaders,[['builtin',false],['image',false]]);
  const loaderPlan=await preview();
  assert.equal(loaderPlan.mode,'partitions');assert.equal(loaderPlan.loader_source,'image');
  assert.deepEqual(loaderPlan.selections,[]);
  await click('fl-edit');mock.reconnect('FIXTURE-C');
  await until(()=>mock.probes.at(-1)?.target_generation==='generation-c','replacement offers built-in loader only');
  await until(async()=>{const v=await state();return v.board.includes('FIXTURE-C') && v.loader==='builtin'
    && v.loaders.some(([value,disabled])=>value==='image'&&disabled);},'unsupported loader cannot remain selected');
  await frame('06-loader-capability-change');
  assert.equal(mock.plans.length,7);assert.deepEqual(posts,[],'no upload or execution request from preview or stale pickers');
  persist({passed:true});
  console.log('Companion source, embedded NOR, EC opt-out, loaders and stale pickers passed.');
}
module.exports={fixture,run};
