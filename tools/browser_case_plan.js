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
    const releaseChecks=[
      {id:'SYS-09',mode:'titanx',title:'内存测试'},
      {id:'GUI-07',mode:'local-desktop',title:'文本编辑器图形界面'},
      {id:'MAN-01',mode:'manual',title:'键鼠实物抽测'},
    ];
    const setup=['GUI-01','GUI-02','GUI-03','GUI-17'].map((id,i)=>({id,mode:'setup',title:'首次设置 '+(i+1)}));
    releaseChecks.push(...setup);
    const verifyItem={...item,id:'shell-'+'a'.repeat(24),name:'核对候选镜像、内核与包清单'};
    f.templates=[];f.saves=[];
    const names={flash:'刷写系统镜像',shell:item.name,check:'核对操作系统',titanx:'软件重启与唤醒',visual:'检查应用窗口与标题'};
    const response=(data,status=200)=>Promise.resolve(Response.json(data,{status}));
    window.fetch=(input,init)=>{
      const url=new URL(input instanceof Request? input.url:input,location.href);
      const path=url.pathname,query=Object.fromEntries(url.searchParams);
      if (path==='/api/case-plans') {
        const {action,template,plan,request_id,key,serial,connection_id,review,confirm_flash}=JSON.parse(init.body);
        const target={key,serial,connection_id};
        if (action==='template') {
          if (request_id || review || plan || confirm_flash) f.unexpected.push('template writes');
          f.templates.push(template);
          const steps=[{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180}];
          const verify=()=>template.verify_case && steps.push({kind:'shell',...template.verify_case,channels:['adb']});
          const local=template.suite==='local-desktop';
          verify();
          if(template.suite==='setup'){
            if(template.chip!=='K1' || serial!=='DEMO-001') return response({error:'Wrong demo board'},409);
            const selected=setup.filter(c=>template.checks.includes(c.id)).map((c,i)=>{
              const step=steps.push({kind:'visual',stage:'team-setup',desktop_transport:'usb',case_id:'TX-'+(31+i),
                case_code:'SETUP_'+i,visual_sha256:'a'.repeat(64),catalogue_revision:'c'.repeat(64)});
              return {...c,step,project:'K3'};
            });
            verify();
            if(f.swapSetup) selected.reverse();
            return response({...target,template_id:template.id,chip:template.chip,suite:template.suite,
              plan:{name:'Debian '+template.chip+' · 首次设置',steps},
              coverage:{catalogue_count:releaseChecks.length,verify_case:!!template.verify_case,selected,
                excluded:{other_phases:releaseChecks.filter(c=>!template.checks.includes(c.id)).map(c=>c.id)}}});
          }
          const row={...releaseChecks[local?1:0],step:steps.length+1};
          if (local) {
            steps.push({kind:'visual',stage:'login-desktop',desktop_transport:'usb',case_id:row.id,catalogue_revision:'c'.repeat(64)});
          } else {
            row.project=template.chip;row.requires='memtester';
            steps.push({kind:'titanx',case_id:'21',case_code:'MEMORY',project:template.chip,rounds:1,board_script_sha256:'b'.repeat(64)});
          }
          verify();
          if (f.corruptVerify) steps.at(-1).channels=['ssh'];
          return response({...target,template_id:template.id,chip:template.chip,suite:template.suite,
            plan:{name:'Debian '+template.chip+' · '+row.title,steps},
            coverage:{catalogue_count:releaseChecks.length,verify_case:!!template.verify_case,selected:[row],excluded:{
              manual_sampling:['MAN-01'],other_phases:[local?'SYS-09':'GUI-07',...setup.map(c=>c.id)]}}});
        }
        if(action==='preview' && plan.name==='Debian K1 · 首次设置'){
          const steps=plan.steps.map(s=>s.kind!=='visual'?s:{...s,code:s.case_code,personal:true,target:'desktop',chip:'K1',project:'K3',
            required_system:'debian',required_desktop:'gnome',execution_mode:'ai_visual',device_code:'example:3',release_check:setup[Number(s.case_id.slice(3))-31].id});
          if (f.movedSetup) steps.find(s=>s.kind==='visual').device_code='example:4';
          return response({...target,steps,review:'setup-preview',writes_disk:false});
        }
        if (action==='preview' && plan.steps[0]?.kind==='mixed') {
          const m=f.mixed;
          if (plan.steps[0].case_id!==m.id || plan.steps[0].case_revision!==m.revision) f.unexpected.push('stale mixed');
          const steps=m.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],case_id:s.case_id,revision:s.case_revision,
            mixed_id:m.id,mixed_name:m.name,mixed_revision:m.revision,mixed_step:i+1}));
          if (f.staleMixed) steps[1].mixed_revision--;
          const expanded_steps=structuredClone(m.steps);
          if (f.replacedMixed) expanded_steps[0].case_id='shell-'+'6'.repeat(24);
          return response({...target,steps,expanded_steps,review:'mixed-preview',writes_disk:false});
        }
        if (action==='preview' && plan.team_batches) {
          const steps=plan.steps.map((s,i)=>({...s,code:s.case_code,personal:true,target:'board',
            device_code:'pc-example:1',execution_mode:'script',script_sha256:s.board_script_sha256,
            total_rounds:s.rounds,team_batch:1,batch_index:i+1}));
          if (f.staleBatch==='device') steps[1].device_code='pc-example:2';
          if (f.staleBatch==='hash') steps[1].script_sha256='4'.repeat(64);
          return response({...target,steps,team_batches:f.staleBatch==='legacy'?undefined:plan.team_batches,
            review:'batch-preview',writes_disk:false});
        }
        if (action==='preview' && plan.steps[1]?.temporary_upload) {
          const steps=plan.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],target:'board',code:s.case_code,project:s.project,
            case_id:s.case_id,revision:s.case_revision,execution_mode:'script',script_sha256:s.board_script_sha256,
            temporary_role:['prepare','test','cleanup'][i],temporary_command_sha256:i!==1?'b'.repeat(64):undefined,
            temporary_upload:{...plan.steps[1].temporary_upload}}));
          if (f.staleUpload) steps[2].temporary_upload.sha256='0'.repeat(64);
          return response({...target,steps,review:'upload-preview',writes_disk:false});
        }
        const steps=plan.steps.map((s,i)=>({kind:s.kind,name:names[s.kind],...(s.kind==='flash' && {image,
          skip_ec:!!s.skip_ec,target_storage:s.target_storage,verify:s.verify}),
          ...(s.kind==='visual' && {desktop_transport:s.desktop_transport,code:s.case_code,required_system:'debian',required_desktop:'gnome'}),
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
      if (path==='/api/board-test-cases') {
        if (init?.method!=='POST') return response({cases:[item,verifyItem,...(f.mixed?[f.mixed]:[])]});
        const body=JSON.parse(init.body);
        if (body.target!=='mixed' || body.client_id || body.id!==f.mixed?.id || body.revision!==f.mixed?.revision) {
          f.unexpected.push('invalid catalogue save');
          return response({error:'unmatched write'},400);
        }
        f.saves.push(body);
        f.mixed={...body,kind:'mixed',revision:(body.revision||0)+1,id:'mixed-'+'e'.repeat(24)};
        if (f.saves.length===1) return Promise.reject(new TypeError('lost save response'));
        return response({case:f.mixed});
      }
      if (path==='/api/image-library') return response({artifacts:[image]});
      if (path==='/api/visual-case-catalog') return response({revision:'c'.repeat(64),
        ...(query.template==='debian-release' && {debian_release_template:true,release_checks:releaseChecks,debian_release_k1_setup:f.setup}),
        cases:[{id:'window',title:names.visual,session:'desktop'}]});
      if (path==='/api/team-test-cases') return response({configured:true,personal:true,plans:[],cases:[],total:0,page:1,page_size:20});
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
  await click('.plan-board:nth-last-of-type(1) input');
  const fieldValue = async (label,value) => {
    await run((label,value)=>{
      const el=[...document.querySelectorAll('#case-plan-editor .plan-step-config label')]
        .find(row=>row.textContent.includes(label))?.querySelector('select');
      if (!el || ![...el.options].some(option=>option.value===value)) throw Error('Missing option for '+label);
      el.value=value;
      el.dispatchEvent(new Event('change',{bubbles:true}));
    },label,value);
  };
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('芯片与板载存储','K3');
  await fieldValue('测试阶段','smoke');
  await fieldValue('检查范围','SYS-09');
  await fieldValue('候选核版','shell-'+'a'.repeat(24));
  await snapshot('release-template');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  await click(root+' .plan-step-config > summary');
  await waitText(root,'需提前准备 memtester');
  await waitText(root,'现场抽测');
  await snapshot('release-coverage');
  await size(390);await snapshot('mobile-release');await size(1480);
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('测试阶段','local-desktop');
  await fieldValue('检查范围','GUI-07');
  await waitText(root,'仅使用 USB');
  await press('生成计划草稿');
  await waitText(root,'仅 USB');
  const templates=await evaluate('planFixture.templates');
  assert.equal(templates.length,2);
  assert.deepEqual(templates[0],{id:'debian-release',chip:'K3',suite:'smoke',checks:['SYS-09'],
    verify_case:{case_id:'shell-'+'a'.repeat(24),case_revision:3}});
  assert.equal(templates[1].desktop_transport,'usb');
  assert.deepEqual(templates[1].checks,['GUI-07']);
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await evaluate('planFixture.corruptVerify=true');
  await press('生成计划草稿');
  await waitText(root,'生成的步骤与所选条件不一致');
  await evaluate('planFixture.corruptVerify=false');
  await press('关闭');
  await press('＋ 新建计划');
  const selectDemo = async serial => {
    await run(serial=>{
      for (const label of document.querySelectorAll('.plan-board')) {
        const box=label.querySelector('input');
        if(box.checked!==(label.querySelector('small').textContent===serial)) box.click();
      }
    },serial);
    assert.deepEqual(await evaluate("[...document.querySelectorAll('.plan-board input:checked')].map(x=>x.closest('label').querySelector('small').textContent)"),[serial]);
  };
  await selectDemo('DEMO-001');
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('芯片与板载存储','K1');
  await fieldValue('测试阶段','setup');
  assert.equal(await evaluate("!!document.querySelector('option[value=setup-all]')"),false);
  await press('关闭');
  await evaluate('planFixture.setup=true');
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await waitText(root,'辅助功能菜单和语言搜索框');
  await snapshot('k1-observe');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 1 项');
  assert.deepEqual(await evaluate('planFixture.templates.at(-1).checks'),['GUI-01']);
  await press('Debian 发版自测');
  await waitText(root,'芯片与板载存储');
  await fieldValue('检查范围','setup-all');
  await evaluate('planFixture.swapSetup=true');
  await press('生成计划草稿');
  await waitText(root,'生成的步骤与所选条件不一致');
  await evaluate('planFixture.swapSetup=false');
  await press('生成计划草稿');
  await waitText(root,'发版清单 · 已选 4 项');
  assert.deepEqual(await evaluate('planFixture.templates.at(-1).checks'),['GUI-01','GUI-02','GUI-03','GUI-17']);
  assert.equal(await evaluate('planFixture.templates.at(-1).desktop_transport'),'usb');
  for(const moved of [true,false]){
    await evaluate('planFixture.movedSetup='+moved);
    await press('核对计划');
    await waitText(root,moved?'首次设置的板卡、项目或步骤与草稿不一致':'K1 · example:3 · GUI-17');
    if(!moved) await snapshot('k1-setup-preview');
    await press('返回编辑');
  }
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  await press('＋ 新建计划');
  await selectDemo('DEMO-002');
  await click('.plan-board:nth-last-of-type(1) input');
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
  const batch={name:'同板脚本',steps:[1,2].map(n=>({kind:'titanx',case_id:String(n),
    case_code:'sample_'+n,project:'Demo',board_script_sha256:String(n).repeat(64),rounds:1}))};
  for(const group of [[],null,[[1,1]],[[2,1]],[[1,3]],[[1,2],[1,2]]]){
    await load({...batch,team_batches:group});
    await waitText(root,'请检查合批步骤');
  }
  await load(batch);
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(3)');
  await press('与上一步合批');
  await waitText(root,'共用一个 TitanX 计划');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),
    {...batch,team_batches:[[1,2]]});
  if (!await evaluate("document.querySelectorAll('.plan-board input:checked').length")) await click('.plan-board input');
  for(const mode of ['legacy','device','hash','ok']){
    await run(v=>{planFixture.staleBatch=v;},mode);
    await press('核对计划');
    await waitText(root,mode==='ok'?'第 2 项 · pc-example:1':'合批步骤、设备或项目不匹配');
    assert.deepEqual(await evaluate('planFixture.start'),[]);
    if(mode==='ok') await snapshot('batch-preview');
    await press('返回编辑');
  }
  await run(()=>document.querySelectorAll('.plan-board input:checked').forEach(b=>b.click()));
  await click('.plan-row:nth-child(3) .plan-actions button:nth-child(3)');
  await press('拆分批次');
  await press('计划 JSON');
  assert.deepEqual(await evaluate("JSON.parse(document.querySelector('#case-plan-editor textarea').value)"),batch);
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
  await waitText(root,'仅限 Debian GNOME');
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
  await size(1480);
  await click('#board-tests-catalogue-tab');
  await click('#board-tests-local-tab');
  await until(()=>evaluate('document.querySelector("#board-tests-new-case")?.disabled===false'),'mixed library');
  await click('#board-tests-new-case');
  await snapshot('new-case');
  await click('#case-start-mixed');
  await waitText(root,'启动应用并核对进程');
  await change(root+' input.plan-name','应用启动与桌面检查');
  assert.equal(await evaluate("document.querySelector('#board-tests-catalogue-tab').getAttribute('aria-pressed')"),'true');
  await fieldValue('上位机或板端脚本',shell.case_id);
  await waitText(root,'按命令选路');
  assert.ok(await evaluate("document.querySelector('#case-plan-editor .plan-footer .pri').disabled"));
  await press('完成');
  await press('＋ 添加步骤');
  await waitText(root,'检查应用窗口与标题');
  await fieldValue('DeckLab AI','window');
  await press('完成');
  await snapshot('mixed');
  await press('保存混合用例');
  await waitText('#case-catalogue','编辑混合用例');
  assert.equal(await evaluate('planFixture.saves.length'),1,'lost save response must not replay');
  await press('编辑混合用例','#case-catalogue');
  await waitText(root,'执行顺序 · 2 步');
  await change(root+' input.plan-name','应用启动与桌面检查（修订）');
  await press('保存混合用例');
  await waitText('#case-catalogue','编辑混合用例');
  const saved=await evaluate('planFixture.saves');
  assert.equal(saved.length,2);
  assert.equal(saved[1].revision,1);
  assert.deepEqual(saved[1].steps,[shell,{kind:'visual',case_id:'window',stage:'desktop',catalogue_revision:'c'.repeat(64)}]);
  await click('#case-plan-tab');
  await waitText(root,'执行顺序 · 4 步');
  await press('＋ 新建计划');
  await click('#board-tests-catalogue-tab');
  await waitText('#case-catalogue','编辑混合用例');
  await click('#case-local-add-step');
  await waitText(root,'执行顺序 · 1 步');
  if (!await evaluate("document.querySelector('.plan-board input:checked')")) await click('.plan-board input');
  await evaluate('planFixture.staleMixed=true');
  await press('核对计划');
  await waitText(root,'混合用例预检与保存的版本或顺序不符');
  await press('返回编辑');
  await evaluate('planFixture.staleMixed=false;planFixture.replacedMixed=true');
  await press('核对计划');
  await waitText(root,'混合用例预检与保存的版本或顺序不符');
  await press('返回编辑');
  await evaluate('planFixture.replacedMixed=false');
  await press('核对计划');
  await waitText(root,'可提交');
  await waitText(root,'版本 2 · 第 2 步');
  await press('返回编辑');
  await press('计划 JSON');
  const temporary_upload={request_id:'7'.repeat(32),sha256:'a'.repeat(64),size:2048,boot_id:'11111111-1111-4111-8111-111111111111'};
  const bound={name:'使用已核验的工具',steps:[{...shell,channels:['adb']},
    {kind:'titanx',case_id:'25',case_code:'CASE-25',project:'Demo',rounds:1,board_script_sha256:'1'.repeat(64),temporary_upload},
    {...shell,channels:['adb'],case_id:'shell-'+'d'.repeat(24)}]};
  await load(bound);
  await waitText(root,'执行顺序 · 3 步');
  if (!await evaluate("document.querySelector('.plan-board input:checked')")) await click('.plan-board input');
  await evaluate('planFixture.staleUpload=true');
  await press('核对计划');
  await waitText(root,'清理范围与计划不一致');
  await press('返回编辑');
  await evaluate('planFixture.staleUpload=false');
  await press('核对计划');
  await waitText(root,'同意失败或取消后的清理');
  await waitText(root,temporary_upload.boot_id);
  await waitText(root,'清理临时文件');
  await waitText(root,'可提交');
  await snapshot('temporary');
  assert.deepEqual(await evaluate('planFixture.start'),[]);
  assert.deepEqual(await evaluate('planFixture.unexpected'),[]);
  return {mixedSaveRecovery:true, releaseTemplate:true, unstartedStepsOnly:true,planEditor:true,independentBoards:2,explicitFlash:true,lookupAfterDisconnect:true,reload:true};
};
