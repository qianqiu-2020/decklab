'use strict';

// Exercise the public protocol without relying on a particular installation.
const assert=require('node:assert/strict');
const path=require('node:path');
const {buildSync}=require('../frontend/node_modules/esbuild');
const {outputFiles}=buildSync({stdin:{resolveDir:path.join(__dirname,'../frontend/src/browser-modules/board-tests'),
  contents:"export * from './release-layers'; export * from './release-template'"},bundle:true,format:'iife',globalName:'layers',write:false});
const {fullGroups,confirmedSelection,checkedTemplate,releaseRequest,selection,layerHint}=require('node:vm').runInNewContext(
  outputFiles[0].text+';layers',{window:{preact:require('../frontend/node_modules/preact')}});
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
const form={chip:'K1',check:'',verify:'',layer:'kernel',phase:'daily',suite:'board',rounds:500};
const request=(edits,cat=catalogue)=>releaseRequest({...form,...edits},[],cat);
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
console.log('ok - complete daily retains all 46 cases and rejects a partial catalogue or changed sixth batch');
