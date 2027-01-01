'use strict';

// Exercise the public protocol without relying on a particular installation.
const assert=require('node:assert/strict');
const path=require('node:path');
const {buildSync}=require('../frontend/node_modules/esbuild');
const {outputFiles}=buildSync({stdin:{resolveDir:path.join(__dirname,'../frontend/src/browser-modules/board-tests'),
  contents:"export * from './release-layers'; export * from './release-template'; export {pinyin} from './pinyin'; export * from './release-image'; export {pendingSteps,readPlan} from './case-plan-model'"},bundle:true,format:'iife',globalName:'layers',write:false});
const {pinyin,pendingSteps,readPlan,attachRelease,checkedDownloads,compatibleImage,preparedImages,flashDefaults,verifiedFlash,diskChoices,fullGroups,confirmedSelection,checkedTemplate,releaseRequest,selection,layerHint}=require('node:vm').runInNewContext(
  outputFiles[0].text+';layers',{window:{preact:require('../frontend/node_modules/preact')}});
// Cancelling a plan cannot remove its board/image gate on resume, nor
// replay the already completed test. Keep just one verifier at the join.
{
  const check={kind:'check',image_task_id:'3'.repeat(24)},verify={kind:'shell',image_task_id:check.image_task_id};
  const one={kind:'titanx',case_id:'1'},two={kind:'titanx',case_id:'2'};
  const steps=[check,verify,one,verify,two,verify];
  for (const done of [1,2,3,4]) {
    assert.deepEqual([...pendingSteps(steps,done)],done<3 ? steps : [check,verify,two,verify]);
  }
  assert.deepEqual([...pendingSteps([check,one,two],2)],[check,two]);
  assert.deepEqual([...pendingSteps([one,two],1)],[two]);
  assert.equal(steps.length,6);
}
const view={rounds:{'RBT-01':3,'PWR-02':10,aging:500},groups:{smoke:21,system:22},batch:['SYS-08','SYS-09','SYS-11','TX-13','TX-14','TX-15','TX-16','TX-17'],
  system:['TX-18','TX-19'],layers:[
    {key:'delivery'},{key:'kernel',group_id:31,checks:['FW-01','FW-02'],daily:['SYS-09']},
    {key:'io',group_id:32,checks:['NET-01']},{key:'system',group_id:33,checks:['SYS-01'],station:['system']},
    {key:'media',group_id:34,checks:['GPU-01'],daily:['TX-13']},
    {key:'desktop',group_id:35,checks:['APP-01'],station:['setup','pinyin','desktop']},
    {key:'power',station:['aging']},
  ]};
const catalogue={debian_release_layers:true,release_selection:view};
const board={key:'test',serial:'EXAMPLE',connection_id:'fixture'};
const form={chip:'K1',check:'',layer:'kernel',phase:'daily',suite:'board',rounds:500};
const request=(edits,cat=catalogue)=>releaseRequest({...form,...edits},cat);
const power={...form,layer:'power'};
assert.match(layerHint(power,view),/软件重启 3 次，连续完成 10 次系统深度挂起和定时唤醒/);
assert.match(layerHint({...power,phase:'release'},view),/默认各 500 轮/);
assert.match(layerHint(power,{...view,rounds:{...view.rounds,'PWR-02':7}}),/连续完成 7 次/);
for(const rounds of [undefined,{}, {...view.rounds,'PWR-02':500},{...view.rounds,'RBT-01':0},{...view.rounds,aging:10}]){
  assert(!selection({...catalogue,release_selection:{...view,rounds}}));
}
for(const value of [false,'true',undefined]){
  const old={...catalogue,debian_release_layers:value};
  assert(!selection(old));
  assert.throws(()=>request({},old));
}
for(const edits of [{layer:'power',suite:'aging'},{layer:'desktop',suite:'setup'},{layer:'system',suite:'system',chip:'K3'},
  {layer:'system',suite:'system',phase:'release'},{suite:'daily-batch',check:'SYS-09'},{check:'NET-01'},{check:'RBT-01'}]){
  assert.throws(()=>request(edits));
}
assert.equal(request({layer:'power',phase:'release',suite:'aging'}).rounds,500);
for(const chip of ['K1','K3']){
  for(const [suite,layer,ids,group] of [['board','kernel',['FW-01','FW-02'],31],['board','desktop',['APP-01'],35],
    ['daily-batch','media',view.batch,21],['system','system',view.system,22]]){
    if(chip==='K1' && suite==='system') continue;
    const args=request({chip,layer,suite,phase:suite==='system'?'release':'daily'});
    assert.equal(args.rounds,undefined);
    assert.equal(args.layer,suite==='board'?layer:undefined);
    const selected=ids.map((id,i)=>({id,step:i+2,title:id,project:'Debian',
      ...(id==='SYS-09' && {requires:'memtester'}),...(layer==='desktop' && {required_desktop:'gnome'})}));
    const steps=[{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180},
      ...ids.map((id,i)=>({kind:'titanx',case_id:id.startsWith('TX-')?id.slice(3):String(50+i),
        case_code:'EXAMPLE_'+i,project:'Debian',rounds:1,[suite==='system' && i===1?'script_sha256':'board_script_sha256']:'a'.repeat(64)}))];
    const plan={name:'Example',steps,...(suite==='daily-batch' && {team_batches:[selected.map(r=>r.step)]})};
    const response={...board,template_id:'debian-release',chip,suite,plan,coverage:{
      catalogue_count:selected.length,verify_case:false,selected,excluded:{},group_id:group,...(suite==='board' && {layer})}};
    const read=r=>checkedTemplate(r,board,args,selected,catalogue);
    const draft=read(response);
    assert.throws(()=>read({...response,coverage:{...response.coverage,group_id:999}}));
    const swapped=structuredClone(response);
    swapped.coverage.selected.reverse();
    if(ids.length>1) assert.throws(()=>read(swapped));
    const moved=structuredClone(response);
    moved.plan.steps[1].rounds=500;
    assert.throws(()=>read(moved));
    const preview={...board,steps:steps.map((s,i)=>i ? {kind:'titanx',target:s.script_sha256?'pc':'board',
      personal:true,effective:true,device_code:'example:1',execution_mode:'script',chip,project:'Debian',
      required_system:'debian',required_desktop:selected[i-1].required_desktop,script_sha256:'a'.repeat(64),
      case_id:s.case_id,code:s.case_code,release_check:selected[i-1].id}:s)};
    assert(confirmedSelection(response,draft,preview));
    assert(!confirmedSelection(response,draft,{...preview,connection_id:'changed'}));
    for(const change of [{personal:false},{required_system:''},{device_code:''},{chip:'wrong'},{target:'pc'},
      {script_sha256:'0'.repeat(64)},{release_check:'unknown'},{required_desktop:layer==='desktop'?undefined:'gnome'}]){
      assert(!confirmedSelection(response,draft,{...preview,steps:preview.steps.map((s,i)=>i===1?{...s,...change}:s)}));
    }
  }
}
console.log('ok - Debian layer drafts preserve original groups, scripts, board identity and desktop gates');

// Generated examples use no team credentials or live platform identifiers.
const fullView=structuredClone(view);
const group=(suite,layer,group_id,checks)=>({suite,layer,group_id,checks});
const inventory=fullView.full=[group('daily-batch','kernel',view.groups.smoke,view.batch)];
[7,8,10,4,9].forEach((n,i)=>{
  const layer=fullView.layers[i+1];
  layer.checks=Array.from({length:n},(_,j)=>'SAMPLE-'+i+'-'+j);
  inventory.push(group('board',layer.key,layer.group_id,layer.checks));
});
const fullCat={debian_release_full:true,debian_release_layers:true,release_selection:fullView};
const allDaily={suite:'daily',layer:'all'};
assert.equal(request(allDaily,fullCat).suite,'daily');
assert.throws(()=>request(allDaily,catalogue));
assert.throws(()=>request({...allDaily,check:'SYS-09'},fullCat));
assert.throws(()=>request({...allDaily,layer:'io'},fullCat));
assert.equal(fullGroups(fullCat,'version','K1'),undefined);
const gate={kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180};
const daily={name:'Example daily',steps:[gate],team_batches:[]},picked=[];
for(const g of inventory) {
  const batch=[];
  for(const id of g.checks) {
    const step=daily.steps.length+1;
    picked.push({id,title:id,step,project:'Debian',...(id==='SYS-09' && {requires:'memtester'}),
      ...(g.layer==='desktop' && {required_desktop:'gnome'})});
    daily.steps.push({kind:'titanx',case_id:id.startsWith('TX-')?id.slice(3):String(step+100),
      case_code:'EXAMPLE_'+step,project:'Debian',rounds:1,board_script_sha256:'a'.repeat(64)});
    batch.push(step);
  }
  daily.team_batches.push(batch);
}
for(const chip of ['K1','K3']){
  const args=request({...allDaily,chip},fullCat);
  const result={...board,chip,template_id:args.id,suite:'daily',plan:daily,coverage:{
    catalogue_count:picked.length,verify_case:false,selected:picked,excluded:{},groups:structuredClone(inventory)}};
  const read=r=>checkedTemplate(r,board,args,picked,fullCat);
  assert.equal(read(result).steps.length,47);
  const cat={...fullCat,debian_release_image:true,debian_release_after_flash:true};
  // Suite and source are separate. Default must not even read a past write.
  assert.equal(request({...allDaily,chip},cat).auto_image,undefined);
  assert.throws(()=>request({...allDaily,chip,matchPrevious:true},fullCat));
  const auto=request({...allDaily,chip,matchPrevious:true},cat);
  const artifact={id:'a'.repeat(24),name:'Debian-13-GNOME-'+chip+'.tar.gz',sha256:'c'.repeat(64),state:'ready',
    preparation_task:{state:'completed'}};
  const fw={...artifact,id:'b'.repeat(24),sha256:'d'.repeat(64),name:'Debian-13-Firmware-'+chip+'.tar.gz'};
  const available=preparedImages([artifact,fw,{...artifact,state:'expired'},{...artifact,preparation_task:{state:'running'}}]);
  assert.equal(available.length,2);
  const disk=chip==='K1'?'mmc:2':'scsi:0';
  assert.equal(diskChoices(chip).some(([id])=>id==='scsi:0'),chip==='K3');
  assert.equal(checkedDownloads({...artifact,firmware:fw},available).fw,fw);
  assert.throws(()=>checkedDownloads({...artifact,sha256:fw.sha256},available));
  assert.throws(()=>checkedDownloads({...artifact,firmware:artifact},available));
  assert.throws(()=>verifiedFlash({...flashDefaults(),artifact_id:artifact.id},available));
  const flash=verifiedFlash({...flashDefaults(),artifact_id:artifact.id,firmware_artifact_id:fw.id,target_storage:disk},available);
  assert.equal(compatibleImage(artifact,chip),true);
  assert.equal(compatibleImage(fw,chip),false);
  assert.equal(compatibleImage(fw,chip,true),true);
  assert.equal(compatibleImage(artifact,chip,true),false);
  assert.equal(compatibleImage({name:'local-image.tar.gz'},chip),true);
  assert.equal(compatibleImage({name:'Ubuntu-Desktop-'+chip+'.zip'},chip),false);
  assert.throws(()=>verifiedFlash(flash,available,chip==='K1'?'K3':'K1'));
  assert.throws(()=>verifiedFlash({...flash,target_storage:'auto'},available,chip));
  const prefix={name:'OTA',steps:[flash]};
  assert.throws(()=>attachRelease(result,prefix,fullCat));
  const assembled=attachRelease(result,prefix,cat);
  assert.equal(assembled.plan.steps.length,48);
  assert.equal(assembled.plan.steps[1].after_flash,true);
  assert.equal(assembled.coverage.selected[0].step,3);
  assert.equal(assembled.plan.team_batches[0][0],3);
  assert.equal(assembled.plan.steps[0].skip_ec,true);
  assert.equal(assembled.plan.steps[0].verify,'required');
  assert.equal(assembled.plan.steps[0].target_storage,disk);
  assert.equal(daily.steps[0].after_flash,undefined);
  assert.equal(picked[0].step,2);
  assert.throws(()=>pendingSteps(assembled.plan.steps,1));
  assert.throws(()=>pendingSteps(assembled.plan.steps,2));
  for (const edit of [p=>p.steps.shift(),p=>p.steps[1].channels=['ssh'],p=>p.steps[1].after_flash=false,
    p=>p.steps[1].image_task_id=artifact.id,p=>p.steps[1].systems=['ubuntu']]){
    const bad=structuredClone(assembled.plan);delete bad.team_batches;edit(bad);assert.throws(()=>readPlan(bad));
  }
  const upgrade={kind:'shell',case_id:'shell-'+'2'.repeat(24),case_revision:1,channels:['adb']};
  const post=attachRelease(result,{...prefix,steps:[flash,assembled.plan.steps[1],upgrade]},cat);
  assert.equal(post.plan.steps[3].after_flash,undefined);
  assert.equal(post.plan.steps[3].image_task_id,undefined);
  assert.equal(post.plan.steps.filter(s=>s.kind==='flash').length,1);
  assert.equal(post.plan.team_batches[0][0],5);
  const grouped=attachRelease(result,{...daily,steps:[...daily.steps,upgrade]},cat);
  assert.equal(grouped.plan.team_batches.length,2*daily.team_batches.length);
  assert.equal(grouped.plan.team_batches.at(-1).at(-1),grouped.plan.steps.length);
  assert.throws(()=>attachRelease(result,grouped.plan,cat));
  assert.equal(auto.auto_image,true);
  assert.equal(auto.verify_case,undefined);
  const linked=structuredClone(result);
  const consume=r=>checkedTemplate(r,board,auto,picked,cat);
  assert.throws(()=>consume(linked)); // no silent downgrade if the receipt field is missing
  linked.coverage.image=null;
  assert.equal(consume(linked).steps.length,47);
  const task='a'.repeat(24);
  linked.coverage.image={name:'system.tar.gz',sha256:'4'.repeat(64),task_id:task,system_disk:chip==='K1'?'mmc:2':'scsi:0'};
  linked.plan.steps[0].image_task_id=task;
  assert.equal(consume(linked).steps.length,47);
  const binding={case_id:'shell-'+'b'.repeat(24),case_revision:2};
  Object.assign(linked.coverage.image,binding,{firmware_sha256:'a'.repeat(64)});
  linked.coverage.verify_case=true;
  const verify={kind:'shell',...binding,channels:['adb'],image_task_id:task};
  linked.plan.steps.splice(1,0,verify);
  linked.plan.steps.push({...verify});
  linked.plan.team_batches=linked.plan.team_batches.map(batch=>batch.map(i=>i+1));
  linked.coverage.selected.forEach(row=>row.step++);
  assert.equal(consume(linked).steps.length,49);
  assert.throws(()=>attachRelease(linked,prefix,cat));
  checkVersion(chip,linked,cat,verify,flash);
  for(const change of [t=>t.plan.steps.pop(),t=>t.plan.steps[1].case_revision++,
    t=>t.coverage.image.task_id='b'.repeat(24),t=>t.coverage.image.system_disk='other',
    t=>t.plan.team_batches[3][0]--,t=>t.coverage.image='bogus']) {
    const bad=structuredClone(linked);
    change(bad);
    assert.throws(()=>consume(bad));
  }
  for (const change of [t=>t.coverage.groups.pop(),t=>t.plan.team_batches[5].pop(),
    t=>t.plan.steps[46].rounds=500,t=>t.coverage.selected.at(-1).required_desktop=undefined]){
    const changed=structuredClone(result);
    change(changed);
    assert.throws(()=>read(changed));
  }
}
const stale=structuredClone(fullCat);
stale.release_selection.full[5].checks.pop();
assert(!fullGroups(stale,'daily','K1'));
assert(!fullGroups({...fullCat,debian_release_full:false},'daily','K1'));
console.log('ok - auto-linked Daily retains 46 cases and Version keeps both 500-round tests on K1 and K3');

// Reuse the bound daily batches. Version checks surround host actions,
// with just one verification between adjacent reboot and suspend tests.
function checkVersion(chip,linked,cat,verify,flash) {
  const v=structuredClone(linked),view=structuredClone(cat.release_selection);
  const complete={...cat,release_selection:view,revision:'4'.repeat(64),desktop_usb_supported:true,
    session_handoff_supported:true,desktop_checks_supported:true,pinyin_input_supported:true,test_user:'sample'};
  v.suite='version';
  v.plan.steps.pop();
  const {steps}=v.plan,{selected}=v.coverage;
  const addCheck=()=>{if (steps.at(-1).kind!=='shell') steps.push({...verify});};
  for(const suite of ['system','login','desktop-basics','desktop','pinyin','applications','appearance','sound','video-site','aging']) {
    const layer=suite==='aging'?'power':suite==='system'?'system':'desktop';
    const counts={login:4,'desktop-basics':3,desktop:14,applications:4,appearance:3,sound:5,'video-site':1};
    const checks=suite==='aging'?['RBT-01','PWR-02']:suite==='system'?view.system:suite==='pinyin'?[pinyin.id]:
      Array.from({length:counts[suite]},(_,i)=>suite+'-'+i);
    const id=suite==='video-site'?0:view.groups[suite]||40+view.full.length;
    view.groups[suite]=id;
    view.full.push(group(suite,layer,id,checks));
  }
  const options=request({chip,phase:'release',layer:'all',suite:'version',matchPrevious:true},complete);
  v.coverage.groups=fullGroups(complete,'version',chip);
  for(const g of v.coverage.groups.slice(6)) {
    for(const [i,id] of g.checks.entries()) {
      const project=id==='PWR-02'?'K3':'Debian',host=g.suite==='aging'||g.suite==='system'&&i===1;
      if(host) addCheck();
      const step=steps.length+1;
      selected.push({id,title:id===pinyin.id?'拼音输入':id,step,project});
      if(g.layer==='desktop') {
        steps.push({kind:'visual',case_id:id===pinyin.id?id:'TX-'+step,case_code:id===pinyin.id?pinyin.code:'TEST_'+step,
          stage:g.suite==='login'?'team-login':'team-login-desktop',catalogue_revision:complete.revision,
          visual_sha256:id===pinyin.id?pinyin.sha256:'c'.repeat(64),desktop_transport:'usb'});
      } else {
        steps.push({kind:'titanx',case_id:id.startsWith('TX-')?id.slice(3):String(step+100),case_code:'TEST_'+step,
          project,rounds:g.suite==='aging'?500:1,[host?'script_sha256':'board_script_sha256']:'d'.repeat(64)});
      }
      if(host) addCheck();
    }
  }
  v.coverage.catalogue_count=selected.length;
  const read=()=>checkedTemplate(v,board,options,selected,complete);
  assert.equal(read().steps.filter(s=>s.rounds===500).length,2);
  // Version on the current system and after an explicit write share the
  // same 82/84 real-sized checks. Only the daily groups are batched.
  const plain=structuredClone(v);
  const current=request({chip,phase:'release',layer:'all',suite:'version'},complete);
  assert.equal(current.auto_image,undefined);
  delete plain.coverage.image;
  plain.coverage.verify_case=false;
  plain.plan.steps=plain.plan.steps.filter(s=>s.kind!=='shell');
  delete plain.plan.steps[0].image_task_id;
  plain.plan.team_batches=plain.plan.team_batches.map(g=>g.map(n=>n-1));
  plain.coverage.selected.forEach((row,i)=>{row.step=i+2;});
  const checked=checkedTemplate(plain,board,current,selected,complete);
  const count=chip==='K3'?84:82;
  assert.equal(checked.steps.length,count+1);
  const prefixed=attachRelease(plain,{name:'Version',steps:[flash]},complete);
  assert.equal(prefixed.plan.steps.length,count+2);
  assert.ok(Buffer.byteLength(JSON.stringify(prefixed.plan))<=24*1024);
  assert.equal(prefixed.plan.steps[1].after_flash,true);
  assert.deepEqual([...prefixed.plan.steps.slice(2)],checked.steps.slice(1));
  assert.equal(prefixed.plan.team_batches.map(g=>g[0]).join(','),'3,11,18,26,36,40');
  assert.equal(prefixed.coverage.selected.at(-1).step,prefixed.plan.steps.length);
  assert.equal(prefixed.plan.steps.filter(s=>s.rounds===500).length,2);
  steps.at(-1).case_revision++;
  assert.throws(read);
}
