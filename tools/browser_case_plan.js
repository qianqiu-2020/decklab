'use strict';

const assert = require('node:assert/strict');

// The browser only talks to the demo. Hold every mutation here, including the
// reply which is deliberately lost, so that an accidental replay is visible.
module.exports = async function casePlan({evaluate,rpc,until,saveScreenshot}) {
  const run = (fn,...args) => evaluate('(' + fn + ')(' + args.map(x=>JSON.stringify(x)).join(',') + ')');
  const click = selector => run(s=>document.querySelector(s).click(),selector);
  const press = (text,root='#case-plan-editor') => run((t,r)=>{
    const button=[...document.querySelectorAll(r+' button')].find(b=>b.textContent===t && b.checkVisibility());
    if (!button || button.disabled) throw Error('No button '+t+': '+document.querySelector(r).innerText.slice(-250));
    button.click();
  },text,root);
  const change = (s,v) => run((s,v)=>{
    const el=document.querySelector(s);
    el.value=v;
    el.dispatchEvent(new Event('input',{bubbles:true}));
    el.dispatchEvent(new Event('change',{bubbles:true}));
  },s,v);
  const waitText = (s,t) => until(()=>run((s,t)=>document.querySelector(s)?.innerText.includes(t),s,t),t);
  const size = width=>rpc('Emulation.setDeviceMetricsOverride',{width,height:width<600?844:920,deviceScaleFactor:1,mobile:false});
  const snapshot = async name=>{
    const over=await run(()=>[...document.querySelectorAll('#board-tests-dialog,.case-split,.case-work,.plan-scroller,.plan-row,.plan-footer,.plan-step-config,.plan-attempts')]
      .filter(e=>e.checkVisibility() && e.scrollWidth>e.clientWidth+2).map(e=>e.className||e.id));
    if (saveScreenshot) await saveScreenshot('case-plan-'+name+'.png');
    assert.deepEqual(over,[],name+' layout');
  };
  const fixture = (archive=[])=>{
    const original=window.fetch.bind(window);
    const f=window.planFixture={start:[],queries:[],unexpected:[],previews:[],tasks:archive};
    const image={id:'a'.repeat(24),sha256:'b'.repeat(64),name:'桌面候选版.img',state:'ready',preparation_task:{state:'completed'}};
    const item={id:'shell-'+'b'.repeat(24),kind:'shell',revision:3,name:'启动应用并核对进程',timeout:20,commands:[{command:'true'}]};
    const names={flash:'刷写系统镜像',shell:item.name,check:'核对操作系统',titanx:'软件重启与唤醒',visual:'检查应用窗口与标题'};
    const response=(data,status=200)=>Promise.resolve(Response.json(data,{status}));
    window.fetch=(input,init)=>{
      const url=new URL(input instanceof Request? input.url:input,location.href);
      const path=url.pathname,query=Object.fromEntries(url.searchParams);
      if (path==='/api/case-plans') {
        const {action,plan,request_id,key,serial,connection_id,review,confirm_flash}=JSON.parse(init.body);
        const target={key,serial,connection_id};
        const steps=plan.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],...(s.kind==='flash' && {image,
          skip_ec:!!s.skip_ec,target_storage:s.target_storage,verify:s.verify}),
          ...(s.kind==='visual' && {desktop_transport:s.desktop_transport,code:s.case_code}),
          ...(s.stage==='team-login' && plan.steps[i+1]?.stage==='team-login-desktop' && {session_handoff:'lock'}),
          ...(s.kind==='titanx' && {target:'pc',script_channels:['serial'],code:s.case_code})}));
        if (action==='preview') {
          f.previews.push(target);
          if (f.mismatch==='ec') steps[0].skip_ec=false;
          if (f.mismatch==='usb') delete steps[3].desktop_transport;
          if (f.mismatch==='missing') delete steps[4].session_handoff;
          if (f.mismatch==='logout') steps[4].session_handoff='logout';
          if (f.mismatch==='extra') steps[3].session_handoff='lock';
          if (f.mismatch==='code') steps.at(-1).code='OTHER';
          return response({...target,steps,review:'review-'+serial,writes_disk:plan.steps.some(s=>s.kind==='flash')});
        }
        f.start.push({request_id,key,serial,connection_id,review,confirm_flash,plan});
        const id=String(f.start.length).repeat(24);
        const report=steps.slice(0,3).map((s,i)=>({...s,state:'completed',step:i+1,attempts:[]}));
        const a={started:1768022400000,finished:1768022401000,command_index:1};
        report[0].write_result='written';report[0].verify_result='verified';report[0].target_generation='demo-1';
        report[1].os_id='debian';
        report[1].dispatch_check='directory-recovered';report[1].directory_retries=1;
        report[2].attempts=[{...a,channel:'adb',status:'not-issued',reason:'transport-unavailable',request_id:id+'a'},
          {...a,started:a.started+1000,finished:a.finished+1400,channel:'serial',switched_from:'adb',exit_code:0,status:'completed',task_id:'f'.repeat(24),request_id:id+'b'}];
        const task={id,kind:'case-plan',state:'running',request_id,
          progress:{done:3,total:steps.length,degraded:true},targets:[target],board_targets:[serial],created:1768022400,
          result:{case_name:plan.name,case_plan:plan,report}};
        f.tasks.push(task);
        if (f.start.length===1) return Promise.reject(new Error('lost acknowledgment'));
        return response({...target,task_id:id,request_id},202);
      }
      if (path==='/api/tasks' && query.history==='cases') return response({tasks:f.tasks});
      if (path==='/api/task' && (query.id || query.request_id)) {
        f.queries.push(query);
        const t=f.tasks.find(t=>query.id ? query.id===t.id : query.request_id===t.request_id);
        if (!t) return response({error:'原任务不可读'},404);
        return response({task:f.stale ? {...t,request_id:'not-this-request'} : t});
      }
      if (path==='/api/task-cancel') {
        const {id}=JSON.parse(init.body);
        const t=f.tasks.find(t=>t.id===id);
        if (!t || t.cancel_requested) f.unexpected.push('cancel');
        t.cancel_requested=true;
        t.state='cancelled';t.outcome='observed';
        return response({ok:true});
      }
      if (path==='/api/board-test-cases') return response({cases:[item]});
      if (path==='/api/image-library') return response({artifacts:[image]});
      if (path==='/api/visual-case-catalog') return response({revision:'c'.repeat(64),cases:[{id:'window',title:names.visual,session:'desktop'}]});
      if (path==='/api/team-test-cases') return response({configured:true,personal:true,plans:[],groups:[],cases:[],total:0,page:1,page_size:20});
      if (path==='/api/task-start') { f.unexpected.push(path);return response({error:'unexpected'},400); }
      return original(input,init);
    };
    window.confirm=()=>true;
  };
  const open=async()=>{
    await click('#b-station-cases');
    await until(()=>evaluate('document.querySelector("#case-plan-tab")?.checkVisibility()'),'plan tab');
    await click('#case-plan-tab');
  };
  const root='#case-plan-editor',report='#case-plan-report';
  await size(1480);
  await run(fixture);
  await open();
  await press('＋ 添加步骤');
  await waitText(root,'启动应用并核对进程');
  await change('.plan-step-config select','shell-'+'b'.repeat(24));
  await waitText(root,'按命令选路');
  await press('完成');
  await press('计划 JSON');
  const shell=await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value).steps[0]");
  assert.deepEqual(shell,{kind:'shell',case_id:'shell-'+'b'.repeat(24),case_revision:3});
  const testPlan={name:'桌面版安装与升级回归',steps:[
    {kind:'flash',artifact_id:'a'.repeat(24),target_storage:'mmc:2',verify:'required',skip_ec:true},
    {kind:'check',systems:['debian','bianbu'],retries:3,wait_seconds:90},
    {...shell,channels:['adb','serial','ssh'],retries:1},
    {kind:'visual',case_id:'TX-22',case_code:'CASE-22',catalogue_revision:'c'.repeat(64),stage:'team-setup',
      visual_sha256:'f'.repeat(64),desktop_transport:'usb'},
    {kind:'visual',case_id:'TX-23',case_code:'CASE-23',catalogue_revision:'c'.repeat(64),stage:'team-login',
      visual_sha256:'e'.repeat(64),desktop_transport:'usb'},
    {kind:'visual',case_id:'TX-24',case_code:'CASE-24',catalogue_revision:'c'.repeat(64),stage:'team-login-desktop',
      visual_sha256:'a'.repeat(64),desktop_transport:'usb'},
    {kind:'titanx',case_id:'44',case_code:'CASE-44',project:'Demo',script_sha256:'d'.repeat(64),rounds:500},
  ]};
  const load=async p=>{
    await change(root+' textarea',JSON.stringify(p));
    await press('导入为草稿');
  };
  const example=require('../examples/release-selftest.json');
  await load(example);
  await waitText(root,'执行顺序 · 16 步');
  await waitText(root,'每板刷写 2 次');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),example);
  assert.deepEqual(await evaluate('planFixture.previews'),[]);
  await load({...testPlan,command:'unsupported'});
  await waitText(root,'仅支持用例和镜像引用');
  await load({...testPlan,steps:[{...shell,channels:['adb','adb']}]});
  await waitText(root,'仅支持用例和镜像引用');
  await load({...testPlan,steps:[{...testPlan.steps[0],skip_ec:'true'}]});
  await waitText(root,'仅支持用例和镜像引用');
  for (const change of [{stage:'team-desktop'},{desktop_transport:'network'},{desktop_transport:null}]) {
    await load({...testPlan,steps:[{...testPlan.steps[3],...change}]});
    await waitText(root,'仅支持用例和镜像引用');
  }
  await load(testPlan);
  await waitText(root,'仅 USB');
  await waitText(root,'mmc:2');
  await waitText(root,'保留 EC');
  await press('通路策略');
  await waitText(root,'各步不同');
  const choices=await evaluate("[...document.querySelectorAll('#case-plan-editor .plan-step-config select option')].map(x=>x.value)");
  assert.equal(new Set(choices.filter(Boolean)).size,15);
  assert.ok(choices.includes('ssh,serial') && choices.includes('serial,ssh,adb'));
  await press('完成');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),testPlan);
  await load(testPlan);
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(2)');
  await click('.plan-row:nth-child(4) .plan-actions button:nth-child(1)');
  await press('保存草稿');
  await press('删除当前草稿');
  await waitText(root,'草稿已删除');
  await press('保存草稿');
  await click('.plan-board input');
  await click('.plan-board:nth-last-of-type(1) input');
  assert.equal(await evaluate("document.querySelectorAll('.plan-board input:checked').length"),2);
  await snapshot('desktop');
  await size(390);await snapshot('mobile');await size(1480);
  for (const mismatch of ['ec','code','usb','missing','logout','extra']) {
    await evaluate('planFixture.mismatch='+JSON.stringify(mismatch));
    await press('核对计划');
    await waitText(root,'与计划不一致');
    assert.ok(await evaluate("document.querySelector('.plan-footer .pri').disabled && !document.querySelector('.plan-footer input')"));
    assert.deepEqual(await evaluate('planFixture.start'),[]);
    await press('返回编辑');
  }
  await evaluate('delete planFixture.mismatch');
  await press('核对计划');
  await waitText(root,'可提交');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  assert.ok(await evaluate("document.querySelector('.plan-footer .pri').disabled"));
  await waitText(root,'锁定本计划的专用会话');
  await waitText(root,'连续登录开始前须退出已有图形用户会话');
  await snapshot('review');
  await size(390);await snapshot('mobile-review');await size(1480);
  await click('.plan-footer input');
  await press('开始执行');
  await waitText(report,'通路不可用');
  await waitText(report,'ADB → 串口');
  await waitText(report,'设备目录已恢复，板卡和授权核对通过');
  await waitText(report,'目录复查 1 次');
  const sent=await evaluate('planFixture.start');
  assert.equal(sent.length,2);
  assert.notEqual(sent[0].request_id,sent[1].request_id);
  for (const row of sent) {
    assert.equal(row.review,'review-'+row.serial);assert.ok(row.confirm_flash);
    assert.deepEqual(row.plan,testPlan);
  }
  assert.ok((await evaluate('planFixture.queries')).some(q=>q.request_id===sent[0].request_id));
  await waitText(report+' .plan-item:last-child','执行中 3 / 7');
  assert.equal((await evaluate('planFixture.queries')).filter(q=>q.id==='2'.repeat(24) || q.request_id===sent[1].request_id).length,0);
  await snapshot('attempts');
  await press('停止后续步骤',report);
  await until(()=>evaluate('planFixture.tasks[0].cancel_requested'),'cancel');
  await waitText(report,'只复制未执行步骤');
  const archive=await evaluate('planFixture.tasks');
  assert.ok(!archive[1].cancel_requested);
  assert.deepEqual(await evaluate('planFixture.unexpected'),[]);
  await rpc('Page.reload');
  await until(()=>evaluate('typeof planFixture==="undefined" && document.querySelector("#b-station-cases")?.checkVisibility()'),'restored app');
  await run(fixture,archive);
  await open();
  await press('查看上次提交 · 2 块板');
  await waitText(report,'通路不可用');
  await run(()=>{planFixture.stale=true;});
  await click('#case-plan-report .plan-item:last-child');
  await waitText(report,'与原板卡、连接或请求不符');
  await run(()=>{planFixture.stale=false;});
  await press('刷新',report);
  await waitText(report,'停止后续步骤');
  await size(390);await snapshot('mobile-report');
  await click('#case-return-records');
  await waitText('#case-record-list',testPlan.name);
  // Active records sort first. Open the completed cancellation from history.
  await click('#case-record-list li:last-child button');
  await press('查看执行详情','#case-record-detail');
  await waitText(report,'通路不可用');
  await waitText(report,'只复制未执行步骤');
  await waitText(report,'目录复查 1 次');
  await press('只复制未执行步骤',report);
  await waitText(root,'执行顺序 · 4 步');
  await press('计划 JSON');
  const remaining=await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)");
  assert.deepEqual(remaining.steps,testPlan.steps.slice(3));
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  return {unstartedStepsOnly:true,planEditor:true,independentBoards:2,explicitFlash:true,lookupAfterDisconnect:true,reload:true};
};
