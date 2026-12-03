'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const mib=1024**2;
const usb='usb:0', mmc='mmc:0';
const packageImage={id:'a'.repeat(24),name:'Fixture-K3.zip',size:32*mib,state:'ready'};
const override={id:'b'.repeat(24),name:'rootfs.ext4',size:4*mib,state:'ready'};
const disks=[
  {id:mmc,label:'eMMC',size:64*mib,partitions:[{name:'rootfs',offset:mib,size:32*mib}]},
  {id:usb,label:'USB disk',size:128*mib,partitions:[{name:'uboot',offset:mib,size:mib},
    {name:'ESP',offset:2*mib,size:8*mib},{name:'rootfs',offset:10*mib,size:96*mib}]}
];

function fixture() {
  const target={target_id:'fixture-usb-target',target_generation:'attachment-first',serial:'FIXTURE-A',
    chip:'k3',mode:'loader',label:'Fixture',usb:{port_path:[1,2]},present:true};
  const probes=[],plans=[];
  function serve(req,res,url,json) {
    if (req.method==='GET') {
      if (url.pathname==='/api/flash-discover') json({available:true,targets:[target]});
      else if (url.pathname==='/api/tasks') json({tasks:[]});
      else if (url.pathname==='/api/image-library') json({artifacts:[packageImage,override],tasks:[]});
      else if (url.pathname==='/api/flash-events') json({events:[],next_after:0});
      else if (url.pathname==='/api/task') {res.statusCode=404;json({error:'No active fixture task'});}
      else return false;
      return true;
    }
    if (req.method!=='POST' || !['/api/flash-target','/api/flash-plan'].includes(url.pathname)) return false;
    let raw='';
    req.on('data',chunk=>{raw+=chunk;});
    req.on('end',()=>{
      const body=JSON.parse(raw);
      if (body.target_id!==target.target_id || body.target_generation!==target.target_generation) {
        res.statusCode=409;json({error:'Simulated attachment changed'});return;
      }
      if (url.pathname==='/api/flash-target') {
        probes.push(body);json({target,capabilities:{supported:true,can_upload:true,chip:'k3',binding_revision:7,
          target_id:target.target_id,target_generation:target.target_generation,storages:disks,artifacts:[packageImage,override],
          modes:['full','partitions'],ram_boot_supported:true}});
      } else {
        plans.push(body);
        const writes=body.mode==='full'?[{kind:'disk',storage:body.target_storage,size:mib}]:
          body.selections.map(s=>({storage:s.storage,partition:s.partition,artifact_id:s.artifact_id,size:mib}));
        json({inspection:{storages:[...disks].reverse()},plan:{id:'plan-'+plans.length,digest:'d'.repeat(64),
          binding_revision:7,ready:true,write_layout:body.mode==='full',writes}});
      }
    });
    return true;
  }
  return {serve,plans,probes,target,
    reconnect() {target.target_generation='attachment-second';target.serial='FIXTURE-B';}
  };
}

async function run({evaluate,rpc,out,mock,posts}) {
  const el=id=>'document.getElementById('+JSON.stringify(id)+')';
  const row=(medium,partition)=>'document.querySelector('+JSON.stringify(
    '#fl-partitions [data-storage-id="'+medium+'"][data-partition-id="'+partition+'"]')+')';
  const click=id=>evaluate(el(id)+'.click()');
  const change=(node,value)=>evaluate(`{const input=${node};input.value=${JSON.stringify(value)};input.dispatchEvent(new Event('change',{bubbles:true}));}`);
  const snapshot=()=>evaluate(`(() => {
    const $=id=>document.getElementById(id);
    return {stage:$('flash-dialog').dataset.stage,flow:$('flash-dialog').dataset.flow,disk:$('fl-target-storage').value,
      startDisabled:$('fl-start').disabled,planDisabled:$('fl-plan').disabled,all:$('fl-all-partitions').checked,
      mixed:$('fl-all-partitions').indeterminate,board:$('fl-board').textContent,status:$('fl-status').textContent,
      rows:Array.from(document.querySelectorAll('#fl-partitions .fl-partition'),r=>[r.dataset.storageId,
        r.dataset.partitionId,r.querySelector('input').checked,r.querySelector('select').value])};
  })()`);
  const frames=[],browser=(await rpc('Browser.getVersion')).product;
  const persist=extra=>fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({browser,frames,plans:mock.plans,
    probes:mock.probes,otherPosts:posts,...extra},null,2)+'\n');
  async function until(test,label) {
    for(let n=0;n<150;n++){if(await test())return;await new Promise(resolve=>setTimeout(resolve,55));}
    const last=await snapshot();persist({failed:label,last});throw new Error(label+' '+JSON.stringify(last));
  }
  const wait=(expr,label)=>until(()=>evaluate(expr),label||expr);
  const paint=()=>evaluate('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
  async function frame(name){
    const {data}=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(data,'base64'));
    frames.push({name,...await snapshot()});persist({});
  }
  async function open(mode){
    if(await evaluate("!!document.getElementById('b-home-flash-menu')")) await click('b-home-flash-menu');
    await click(mode==='normal'?'b-flash-discover':'b-ram-boot');
    await wait(el('flash-dialog')+'.dataset.flow==='+JSON.stringify(mode)+' && '+el('fl-device')+'.value==='
      +JSON.stringify(mock.target.target_id)+' && !'+el('fl-device')+'.disabled','original '+mode+' entry resolved target');
  }
  async function redraw() {
    await change(el('language-select'),'en');await change(el('language-select'),'zh-CN');await paint();
  }
  async function preview(){
    const count=mock.plans.length;
    await wait('!'+el('fl-plan')+'.disabled && !'+el('fl-plan')+'.hidden');
    await click('fl-plan');
    await until(()=>mock.plans.length===count+1,'preview produced exactly one request');
    await wait(el('flash-dialog')+'.dataset.stage==="review" && !'+el('fl-start')+'.disabled','plan receipt enables confirmation');
    return mock.plans[count];
  }

  await open('normal');
  await change(el('fl-artifact'),packageImage.id);
  await wait(el('fl-target-storage')+'.options.length===3');
  assert.equal((await snapshot()).disk,'','several target disks must not select the first by default');
  await change(el('fl-target-storage'),usb);
  await evaluate(el('fl-target-storage')+'.focus();window.__diskControl='+el('fl-target-storage')+';void 0');
  await redraw();
  assert.deepEqual(await evaluate('[window.__diskControl==='+el('fl-target-storage')+',document.activeElement===window.__diskControl,window.__diskControl.value]'),
    [true,true,usb],'rendering the list preserves the explicit physical disk and focused control');
  const full=await preview();
  assert.equal(full.target_storage,usb);assert.deepEqual(full.selections,[]);
  assert.equal((await snapshot()).disk,usb,'inspected disks in changed order preserve the explicit selection');
  await frame('01-explicit-boot-disk');
  await click('fl-edit');
  await change(el('fl-target-storage'),mmc);
  assert.equal((await snapshot()).startDisabled,true,'old USB-disk plan cannot start after changing target');
  assert.equal((await preview()).target_storage,mmc);
  await click('fl-edit');

  await change(el('fl-mode'),'partitions');
  await wait('!'+el('fl-partitions-field')+'.hidden && !'+el('fl-all-partitions')+'.disabled');
  await click('fl-all-partitions');
  let current=await snapshot();
  assert.equal(current.rows.length,4);assert.equal(current.all,true);
  assert.ok(current.rows.every(r=>r[2] && r[3]===packageImage.id));
  await click('fl-all-partitions');
  assert.ok((await snapshot()).rows.every(r=>!r[2]));
  await click('fl-all-partitions');
  await evaluate(row(mmc,'rootfs')+".querySelector('input').click()");
  const select=row(usb,'rootfs')+".querySelector('select')";
  await change(select,override.id);
  await evaluate(`window.__payload=${select};window.__checkbox=${row(usb,'rootfs')}.querySelector('input');window.__payload.focus();`);
  await redraw();
  assert.deepEqual(await evaluate(`[window.__checkbox===${row(usb,'rootfs')}.querySelector('input'),
    window.__payload===${select},document.activeElement===window.__payload,window.__payload.value]`),
    [true,true,true,override.id],'focused partition and payload controls survive rendering');
  current=await snapshot();
  assert.equal(current.mixed,true);assert.equal(current.all,false);
  assert.equal(current.rows.find(r=>r[0]===mmc && r[1]==='rootfs')[2],false);
  await frame('02-boot-and-rootfs-selections');
  const selected=await preview();
  assert.equal(selected.mode,'partitions');
  assert.deepEqual(selected.selections.map(s=>[s.storage,s.partition,s.artifact_id]).sort(),
    [[usb,'ESP',packageImage.id],[usb,'rootfs',override.id],[usb,'uboot',packageImage.id]].sort());
  assert.equal(Object.hasOwn(selected,'target_storage'),false,'partition payloads are each scoped to a disk and partition');
  await frame('03-partition-preview');
  await click('fl-edit');
  await evaluate(row(usb,'ESP')+".querySelector('input').click()");
  assert.equal((await snapshot()).startDisabled,true);
  assert.equal(mock.plans.length,3);

  await evaluate(row(usb,'rootfs')+".querySelector('.fl-choose-file').click()");
  await wait(el('image-store-dialog')+'.open','open an artifact picker scoped to the first attachment');
  const use='Array.from(document.querySelectorAll("#is-list .is-row")).find(r=>r.querySelector("strong")?.textContent==="rootfs.ext4")?.querySelector("button")';
  await wait('('+use+')?.textContent==="使用"','cached raw payload');
  mock.reconnect();
  await until(()=>mock.probes.at(-1)?.target_generation===mock.target.target_generation,'USB watcher checks the new attachment generation');
  await wait(el('fl-board')+'.textContent.includes("FIXTURE-B") && !'+el('fl-device')+'.disabled');
  await evaluate('('+use+').click()');
  await wait(el('is-status')+'.textContent.includes("已变化")','old artifact-picker callback rejected');
  await click('is-close');
  assert.deepEqual(await evaluate('[window.__checkbox.isConnected,window.__payload.isConnected]'),[false,false]);
  await evaluate("window.__checkbox.click();window.__payload.value="+JSON.stringify(override.id)+";window.__payload.dispatchEvent(new Event('change',{bubbles:true}));");
  current=await snapshot();
  assert.ok(current.rows.every(r=>!r[2]&&!r[3]));assert.equal(current.disk,'');assert.equal(current.startDisabled,true);
  assert.equal(mock.plans.length,3);
  await frame('04-stale-picker-after-reconnect');

  await click('fl-close');await open('ram');
  assert.deepEqual(await evaluate(`['fl-write-section','fl-partitions-field','fl-target-storage-field','fl-start']
    .map(id=>document.getElementById(id).checkVisibility())`),[false,false,false,false]);
  assert.equal(await evaluate(el('fl-ram-boot')+'.checkVisibility()'),true);
  await frame('05-memory-boot-hides-writing');
  assert.deepEqual(posts,[],'only target capability reads and plan previews were requested');
  persist({passed:true});
  console.log('Explicit disks, partition payloads, boot partitions, stale selections and RAM UI passed.');
}
module.exports={fixture,run};
