'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const imageId = 'd'.repeat(24);
const images = [{id:imageId,name:'Buildroot-K3.zip',size:1048576,sha256:'a'.repeat(64)},
  {id:'e'.repeat(24),name:'Buildroot-Firmware-K3.tar.gz',size:4096,sha256:'e'.repeat(64)}];
const targets = [2,3].map(port => ({target_id:'usb-' + port,target_generation:'attachment-' + port,
  label:'USB ' + port,chip:'k3',stream_flash_extended:true,mode:'loader',present:true,usb:{port_path:[1,port]}}));
const storage = {id:'emmc',size:8*1024**3,partitions:[{id:'rootfs',size:4*1024**3}]};

function fixture() {
  const requests=[], reads=[], tasks=new Map(), waiting=new Map();
  let seq=0;
  function hold(route) {
    const gate = {};
    waiting.set(route,gate);
    return gate;
  }
  function serve(req,res,url,json) {
    const r=url.pathname;
    if (req.method==='GET') {
      if (['/api/tasks','/api/task','/api/flash-discover','/api/flash-events'].includes(r)) reads.push(req.url);
      if (r==='/api/flash-discover') json({targets,available:true});
      else if (r==='/api/image-library') json({artifacts:images,tasks:[]});
      else if (r==='/api/tasks') {
        const target=url.searchParams.get('target_id'), gen=url.searchParams.get('target_generation');
        json({tasks:[...tasks.values()].filter(task=>(!target || task.flash.target_id===target)
          && (!gen || task.flash.target_generation===gen))});
      }
      else if (r==='/api/flash-events') {
        const gate = waiting.get(r);
        if (gate) {
          waiting.delete(r);
          gate.release = page => json(page);
        } else json({events:[],next_after:Number(url.searchParams.get('after') || 0)});
      }
      else if (r==='/api/task') {
        const task=tasks.get(url.searchParams.get('id')) || [...tasks.values()].find(t=>t.request_id===url.searchParams.get('request_id'));
        if(task) json({task}); else {res.statusCode=404;json({error:'No such fixture task'});}
      } else return false;
      return true;
    }
    if(req.method!=='POST' || !['/api/flash-target','/api/flash-plan','/api/task-start','/api/flash-stream','/api/task-cancel','/api/flash-selection'].includes(r))
      return false;
    let raw='';
    req.on('data',chunk=>{raw+=chunk;});
    req.on('end',()=>{
      const body=JSON.parse(raw), target=targets.find(t=>t.target_id===body.target_id);
      requests.push({route:r,body});
      const reply=()=>{
        if(!target || target.target_generation!==body.target_generation) {
          res.statusCode=409;return json({error:'The selected simulated USB attachment changed'});
        }
        if(r==='/api/flash-target') return json({target,capabilities:{supported:true,can_upload:true,chip:'k3',
          target_id:target.target_id,target_generation:target.target_generation,binding_revision:17,
          modes:['full','partitions'],storages:[storage],artifacts:images,stream_flash_supported:true,
          stream_flash_extended:true,ram_boot_supported:true}});
        if(r==='/api/flash-plan') return json({plan:{id:'plan-'+(++seq),digest:'b'.repeat(64),binding_revision:17,
          ready:true,write_layout:false,writes:body.selections.map(s=>({storage:s.storage,partition:s.partition,size:1048576}))}});
        if(r==='/api/flash-selection') {
          const current=tasks.get(body.id);
          if(!current || current.flash.target_id!==target.target_id || body.action!=='skip-verification' ||
              current.progress.phase!=='verifying-nor') {
            res.statusCode=409; return json({error:'No matching verification to skip'});
          }
          current.state='completed';
          current.flash.verify_skip_requested=true;
          current.flash.verify_result='skipped';
          current.result={write_result:'completed',verify_result:'skipped',boot_result:'not-requested'};
          res.statusCode=504;
          return json({error:'Fixture response timed out after accepting skip'});
        }
        if(r==='/api/task-cancel') {
          const current=tasks.get(body.id);
          if(!current) {res.statusCode=404;return json({error:'No such task'});}
          Object.assign(current,{state:'cancelled',cancel_requested:true});
          return json({task:current});
        }
        if(r==='/api/task-start' && !['ram-boot','flash'].includes(body.kind)) {
          res.statusCode=400;return json({error:'Unexpected fixture task'});
        }
        const id='simulated-'+(++seq), ram=body.kind==='ram-boot', stream=r==='/api/flash-stream';
        const task={id,actor:'web',kind:ram?'ram-boot':'flash',state:'running',request_id:body.request_id,
          targets:[],board_targets:[],flash_targets:[{target_id:target.target_id,generation:target.target_generation}],
          flash:{request_id:body.request_id,target_id:target.target_id,target_generation:target.target_generation,
            operation:stream?'stream':ram?'ram-boot':'flash',write_result:ram?'not-requested':'writing'},
          progress:{phase:ram?'loading':'writing',done:1024,total:65536}};
        tasks.set(id,task);
        json({task});
      };
      const gate=waiting.get(r);
      if(gate) {waiting.delete(r);gate.release=reply;}
      else reply();
    });
    return true;
  }
  return {requests,reads,hold,serve,tasks};
}

async function run({evaluate,rpc,out,mock,posts}) {
  const el=id=>'document.getElementById('+JSON.stringify(id)+')';
  const click=id=>evaluate(el(id)+'.click()');
  const change=(id,value)=>evaluate(`{const e=${el(id)};e.value=${JSON.stringify(value)};e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));}`);
  const hits=route=>mock.requests.filter(x=>x.route===route).map(x=>x.body);
  const shots=[];
  async function until(test,label) {
    for (let n=0;n<120;n++) {if(await test())return;await new Promise(r=>setTimeout(r,45));}
    fs.writeFileSync(path.join(out,'last-failure.json'),JSON.stringify({label,requests:mock.requests,reads:mock.reads,
      state:await evaluate("['fl-board','fl-task-id','fl-device','fl-artifact','fl-status','fl-task-status'].map(id => [id, document.getElementById(id)?.value, document.getElementById(id)?.textContent])")},null,2));
    throw new Error(label+' · '+await evaluate("[document.querySelector('#flash-dialog').dataset,document.querySelector('#fl-status').textContent,document.querySelector('#fl-task-status').textContent].map(x=>typeof x==='object'?JSON.stringify(x):x).join(' ')"));
  }
  const wait=(expr,label)=>until(()=>evaluate(expr),label || expr);
  const ready=id=>wait('!'+el(id)+'.hidden && !'+el(id)+'.disabled',id+' available');
  async function stage(flow,name) {
    await wait(el('flash-dialog')+'.dataset.flow==='+JSON.stringify(flow)+' && '+el('flash-dialog')+'.dataset.stage==='+JSON.stringify(name),'stage '+flow+'/'+name);
    await wait('Array.from(document.querySelectorAll(".fl-stage-list [aria-current=step]"), x=>x.id).join(",")==='+JSON.stringify('fl-step-'+name),
      'current accessible step matches '+flow+'/'+name);
    const titles = {normal:'刷机工作区', fast:'URL 极速刷机', ram:'内存启动'};
    assert.equal(await evaluate(el('fl-title')+'.textContent'), titles[flow]);
  }
  async function open(flow,port) {
    await click({normal:'b-flash-discover',fast:'b-fast-flash',ram:'b-ram-boot'}[flow]);
    await wait(el('fl-device')+'?.options.length===3 && !'+el('fl-device')+'.disabled','enumerate two attachments');
    const probesBefore=hits('/api/flash-target').length;
    await change('fl-device','usb-'+port);
    await until(()=>hits('/api/flash-target').slice(probesBefore).some(b=>b.target_id==='usb-'+port), 'probe requested for USB '+port);
    await wait(el('fl-device')+'.value==='+JSON.stringify('usb-'+port)+' && !'+el('fl-device')+'.disabled',
      'returned capabilities have unlocked the selected USB '+port);
    await wait(flow==='fast'?'!'+el('fl-fast-url')+'.disabled && !'+el('fl-fast-nor-field')+'.hidden':el('fl-artifact')+'.querySelector("option[value='+imageId+']")','target capabilities for '+flow);
    await stage(flow,'setup');
  }
  const capture=async name=>{
    const {data}=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(data,'base64'));shots.push(name);
  };
  await open('normal',2);
  const frameIds = ['fl-title','fl-close','fl-history','fl-verify','fl-target-storage','fl-stage-body',
    'fl-image-section','fl-connect','fl-write-section','fl-review','fl-execution'];
  await evaluate(`void (window.flashFrame = ${JSON.stringify(frameIds)}.map(id => document.getElementById(id)));`);
  const sameFrame = () => evaluate(`${JSON.stringify(frameIds)}.every((id, index) => {
    const nodes = document.querySelectorAll('#' + id);
    return nodes.length === 1 && nodes[0] === flashFrame[index];
  })`);
  assert.equal(await evaluate(el('fl-start')+'.disabled'),true);
  await click('fl-start');
  assert.equal(hits('/api/task-start').length,0);
  await change('fl-artifact',imageId);
  await change('fl-mode','partitions');
  await evaluate(`document.querySelector('#fl-partitions input').click(); const choice=document.querySelector('#fl-partitions select');
    choice.value=${JSON.stringify(imageId)};choice.dispatchEvent(new Event('change',{bubbles:true}));`);
  await ready('fl-plan');
  await click('fl-plan');
  await stage('normal','review');
  await ready('fl-start');
  assert.deepEqual(hits('/api/flash-plan')[0].selections,[{storage:storage.id,partition:'rootfs',artifact_id:imageId}]);
  assert.equal(hits('/api/task-start').length,0);
  await capture('01-review-before-write');
  await click('fl-edit');
  await stage('normal','setup');
  assert.ok(await sameFrame(), 'normal preview and back preserve the workspace sections and controls');
  await evaluate(el('fl-close') + '.focus(); DeckLabI18n.setLocale("en");');
  await wait(el('fl-connect-title') + '.textContent==="Target board" && ' +
    el('fl-source-menu') + '.getAttribute("aria-label")==="Choose image source"', 'workspace labels switch to English');
  await evaluate('DeckLabI18n.setLocale("zh-CN");');
  await wait(el('fl-connect-title') + '.textContent==="目标开发板" && ' +
    el('fl-source-menu') + '.getAttribute("aria-label")==="选择镜像来源"', 'workspace labels switch back to Chinese');
  assert.ok(await sameFrame(), 'language changes preserve the workspace sections and controls');
  assert.equal(await evaluate('document.activeElement?.id'), 'fl-close');
  await click('fl-start');
  assert.equal(hits('/api/task-start').length,0);
  const pendingPlan=mock.hold('/api/flash-plan');
  await click('fl-plan');
  await until(()=>!!pendingPlan.release,'delayed preview');
  await click('fl-close');
  await open('fast',3);
  assert.ok(await sameFrame(), 'URL flashing uses the same workspace sections and controls');
  const countPlans=()=>evaluate("performance.getEntriesByType('resource').filter(e=>new URL(e.name).pathname==='/api/flash-plan').length");
  const completedBefore=await countPlans();
  pendingPlan.release();
  await until(async()=>await countPlans()>completedBefore,'browser receives the former normal preview');
  await stage('fast','setup');
  assert.equal(await evaluate(el('fl-fast-start')+'.disabled'),true);
  await click('fl-fast-start');
  assert.equal(hits('/api/flash-stream').length,0);
  await capture('02-stale-preview-new-mode');
  await change('fl-fast-url','https://images.example.test/Buildroot-K3.zip');
  await ready('fl-fast-start');
  await click('fl-fast-nor');
  const pendingStream=mock.hold('/api/flash-stream');
  await evaluate(el('fl-fast-start')+'.click();'+el('fl-fast-start')+'.click()');
  await until(()=>!!pendingStream.release,'one stream confirmation');
  assert.equal(hits('/api/flash-stream').length,1);
  const fast=hits('/api/flash-stream')[0];
  assert.equal(fast.target_id,'usb-3');assert.equal(fast.target_generation,'attachment-3');
  assert.deepEqual(fast.media,['system','nor']);
  assert.match(fast.request_id,/^[a-f0-9]{32}$/);
  pendingStream.release();
  await stage('fast','run');
  await ready('fl-cancel');
  await capture('03-url-running');
  const cancel=mock.hold('/api/task-cancel');
  await click('fl-cancel');
  await until(()=>!!cancel.release,'cancel submitted for the running stream');
  await click('fl-close');
  await open('ram',2);
  assert.ok(await sameFrame(), 'RAM boot uses the same workspace sections and controls');
  await change('fl-artifact',images[1].id);
  await wait(el('fl-artifact')+'.value==='+JSON.stringify(images[1].id)+' && '+el('fl-ram-boot')+'.disabled',
    'firmware-only source cannot be RAM booted');
  await click('fl-ram-boot');
  assert.equal(hits('/api/task-start').length,0);
  const cancelEntries=()=>evaluate("performance.getEntriesByType('resource').filter(e=>new URL(e.name).pathname==='/api/task-cancel').length");
  const cancelCount=await cancelEntries();
  cancel.release();
  await until(async()=>await cancelEntries()>cancelCount,'previous USB attachment cancellation finished');
  await stage('ram','setup');
  await change('fl-artifact',imageId);
  await ready('fl-ram-boot');
  await capture('04-ram-target-and-image');
  await evaluate(el('fl-ram-boot')+'.click();'+el('fl-ram-boot')+'.click()');
  await stage('ram','run');
  assert.equal(hits('/api/task-start').length,1);
  const ram=hits('/api/task-start')[0];
  assert.equal(ram.kind,'ram-boot');assert.equal(ram.artifact_id,imageId);
  assert.equal(ram.target_id,'usb-2');assert.equal(ram.target_generation,'attachment-2');
  assert.equal(ram.binding_revision,17);
  assert.equal(Object.hasOwn(ram,'plan_id'),false);
  await ready('fl-cancel');
  assert.equal(await evaluate(el('fl-cancel')+'.textContent'),'取消内存启动');
  await capture('05-ram-running');
  await click('fl-cancel');
  await wait(el('flash-dialog')+'.dataset.taskState==="cancelled"','RAM cancellation receipt');
  assert.equal(hits('/api/task-cancel').length,2);
  assert.equal(hits('/api/task-cancel')[1].target_id,'usb-2');
  assert.notEqual(hits('/api/task-cancel')[0].id,hits('/api/task-cancel')[1].id);
  await click('fl-close');
  await open('normal',3);
  await change('fl-artifact',imageId);
  await change('fl-mode','partitions');
  await evaluate(`document.querySelector('#fl-partitions input').click();const part=document.querySelector('#fl-partitions select');part.value=${JSON.stringify(imageId)};part.dispatchEvent(new Event('change',{bubbles:true}));`);
  await click('fl-plan');
  await stage('normal','review');
  const slowEvidence = mock.hold('/api/flash-events');
  await evaluate(el('fl-start')+'.click();'+el('fl-start')+'.click()');
  await stage('normal','run');
  const normal=hits('/api/task-start')[1];
  assert.equal(hits('/api/task-start').length,2);
  assert.equal(normal.kind,'flash');assert.equal(normal.target_id,'usb-3');assert.equal(normal.binding_revision,17);
  assert.match(normal.request_id,/^[a-f0-9]{32}$/);
  assert.ok(normal.plan_id);
  await until(() => !!slowEvidence.release, 'first protocol page remains in flight');
  await capture('06-normal-confirmed');
  const normalTask=[...mock.tasks.values()].find(t=>t.flash.request_id===normal.request_id);
  Object.assign(normalTask.progress,{phase:'verifying-nor'});
  Object.assign(normalTask.flash,{can_skip_verification:true,verify_result:'running',write_result:'completed'});
  await ready('fl-skip-verify');
  const skip=mock.hold('/api/flash-selection');
  await evaluate(el('fl-skip-verify')+'.click();'+el('fl-skip-verify')+'.click()');
  await until(()=>!!skip.release,'skip original verification');
  const skipRequest=hits('/api/flash-selection');
  assert.equal(skipRequest.length,1);
  assert.equal(skipRequest[0].id,normalTask.id);
  assert.equal(skipRequest[0].action,'skip-verification');
  assert.equal(skipRequest[0].target_generation,'attachment-3');
  assert.equal(await evaluate(el('fl-skip-verify')+'.disabled'),true);
  skip.release();
  await wait(el('flash-dialog')+'.dataset.taskState==="completed" && '+el('fl-skip-verify')+'.hidden',
    'finished receipt hides skip-verification');
  assert.equal(hits('/api/task-start').length,2);
  assert.match(await evaluate(el('fl-results')+'.textContent'),/用户跳过，校验未完成/);
  const eventReads = () => mock.reads.filter(url => url.startsWith('/api/flash-events?id='+normalTask.id+'&'));
  assert.equal(eventReads().length, 1, 'status updates do not restart the same pending event read');
  slowEvidence.release({events:[{cursor:1,event:'executor-start',invocation:'slow-flash-event'}],next_after:1});
  await wait(el('fl-events')+'.textContent.includes("slow-flash-event")','delayed protocol page stays visible after task completion');
  await until(() => eventReads().some(url => url.includes('&after=1&')), 'final event read resumes at the new cursor');
  await capture('07-readback-skipped');
  await click('fl-close');
  mock.tasks.clear();
  await open('fast',3);
  const url = 'https://images.example.test/Debian-K3.tar.gz';
  await change('fl-fast-url',url);
  await ready('fl-fast-start');
  await click('fl-fast-start');
  await stage('fast','run');
  const stream = [...mock.tasks.values()][0], debian = 'a'.repeat(64), bianbu = 'b'.repeat(64);
  Object.assign(stream, {state:'failed', error:'分区表后置: stream-layout-builtin-available'});
  Object.assign(stream.flash, {write_result:'not-started', source_url:url, media:['system','nor'],
    builtin_layout:{system_disk:'nvme:0', recommended_sha256:debian, choices:[
      {name:'Debian.tar.gz',family:'debian',archive_sha256:debian}, {name:'Bianbu.tar.gz',family:'bianbu',archive_sha256:bianbu}]}});
  await ready('fl-stream-use-builtin');
  await click('fl-stream-use-builtin');
  assert.deepEqual(await evaluate(`[${el('fl-reenter-dialog')}.open,${el('fl-builtin-layout-choice')}.value]`), [true,'auto']);
  await click('fl-reenter-cancel');
  assert.equal(hits('/api/flash-stream').length,2);
  await click('fl-stream-use-builtin');
  await change('fl-builtin-layout-choice',bianbu);
  await capture('08-explicit-layout-confirmation');
  await evaluate(el('fl-reenter-submit')+'.click();'+el('fl-reenter-submit')+'.click()');
  await until(()=>hits('/api/flash-stream').length===3,'one explicit table confirmation');
  const layout = hits('/api/flash-stream')[2];
  assert.deepEqual([layout.builtin_layout_from,layout.builtin_layout_sha256,layout.target_generation],
    [stream.id,bianbu,'attachment-3']);
  assert.equal(Object.hasOwn(layout,'url'),false);

  await click('fl-close');
  mock.tasks.clear();
  const preparedPlan = {id:'checked-original',ready:true,target_id:'usb-2',target_generation:'unrelated-attachment',
    layout_digest:'layout-after-prepare',writes:[{storage:'emmc',partition:'rootfs',size:1048576}]};
  const evidenceTask = {id:'recover-prepared',kind:'flash',state:'running',progress:{phase:'awaiting-selection'},
    flash_targets:[{target_id:'usb-2',generation:'attachment-2'}],flash:{operation:'flash',target_id:'usb-2',
      target_generation:'attachment-2',write_result:'not-started',confirmation_mode:'full',prepared_plan:preparedPlan,
      inspection:{layout_digest:'layout-after-prepare',storages:[storage]}}};
  mock.tasks.set(evidenceTask.id,evidenceTask);
  await click('b-flash-discover');
  await wait(el('fl-device')+'.options.length===3 && !'+el('fl-device')+'.disabled','enumerate attachments for original task');
  await change('fl-device','usb-2');
  await wait(el('fl-task-id')+'.textContent.includes("recover-prepared")','original preparing task restored');
  await stage('normal','setup');
  assert.match(await evaluate(el('fl-select')+'.textContent'),/预览固件写入与擦除范围/);
  assert.doesNotMatch(await evaluate(el('fl-preview')+'.textContent'),/rootfs/);
  await capture('09-unrelated-prepared-receipt');
  evidenceTask.flash.prepared_plan={...preparedPlan,target_generation:'attachment-2'};
  await stage('normal','review');
  assert.match(await evaluate(el('fl-select')+'.textContent'),/确认固件范围并刷写/);
  assert.match(await evaluate(el('fl-preview')+'.textContent'),/rootfs/);
  assert.equal(hits('/api/flash-selection').length,1,'restoring a reviewed plan does not issue any write');
  await capture('10-matching-prepared-receipt');
  assert.deepEqual(posts,[],'unexpected POST outside the allowed flash fixtures');
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({browser:(await rpc('Browser.getVersion')).product,
    shots,requests:mock.requests,extraPosts:posts,preparedAttachmentChecked:true},null,2)+'\n');
  console.log('Normal, URL and RAM actions, approval boundaries and stale results passed.');
}
module.exports={fixture,run};
