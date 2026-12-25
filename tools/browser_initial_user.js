'use strict';

const assert = require('node:assert/strict');

// Use real page lifetimes and the existing demo plans. Neither the wizard
// nor a live target is needed for this browser-only request/receipt test.
module.exports = async function initialUser({board,reopen,evaluate,rpc,until,saveScreenshot,
    fixture,run,click,press,waitText,open,root,report,size,fieldValue}) {
  const boot='11111111-2222-3333-4444-555555555555';
  const setup=['GUI-01','GUI-02','GUI-03','GUI-17'].map((id,i)=>({
    step:i+1,kind:'visual',state:'completed',stage:'team-setup',name:'首次设置检查 '+(i+1),
    case_id:'TX-'+(11+i),setup_profile:id,desktop_transport:'usb',desktop_cleanup_confirmed:true,lease_released:true,
    desktop_connection:{transport:'usb',provider:'rdp',boot_id:boot},
  }));
  const task={id:'1'.repeat(24),request_id:'demo-first-user-plan',kind:'case-plan',board_targets:[board.serial],
    targets:[board],state:'completed',outcome:'verified',progress:{done:4,total:4},result:{case_name:'首次设置',
      case_plan:{name:'首次设置',steps:setup},report:setup}};
  const install=async (id='',setupTab=false)=>{
    await run(fixture,[task]);
    await run((board,boot,task,id,setupTab)=>{
      const inner=window.fetch;
      const f=window.initialDemo={id,reads:0,posts:0,mutations:[],supported:true,active:true};
      planFixture.pinyinSerial=board.serial;
      planFixture.input=true;
      if (setupTab) sessionStorage.setItem('decklab.case-plans.v1.*.requests',JSON.stringify([
        {board,request_id:task.request_id,task_id:task.id},
      ]));
      const original=()=>({
        run_id:f.id,title:'创建首个用户',stage:'initial-user',created:Math.floor(Date.now()/1000),board,
        boot_id:boot,state:'completed',cases:[],results:[],desktop_transport:'usb',desktop_cleanup_confirmed:true,
        desktop_connection:{transport:'usb',provider:'rdp',boot_id:boot},lease:{id:'original',generation:3},
        released_lease:{id:'original',serial:board.serial,generation:3},lease_released:true,
        initial_user:{state:'created',boot_id:boot,submission_started:true,account_confirmed:true,
          administrator_confirmed:true,account_revision_confirmed:true,wizard_closed:true,session_state:'empty',login_ready:true},
      });
      window.fetch=async (input,init)=>{
        const url=new URL(input instanceof Request?input.url:input,location.href);
        const path=url.pathname,q=url.searchParams;
        const post=init?.method==='POST';
        if (path==='/api/visual-case-catalog') {
          const cat=await (await inner(input,init)).json();
          return Response.json({...cat,initial_user_supported:f.supported});
        }
        if (path==='/api/visual-login-account') {
          if (post) f.mutations.push(path);
          const account={can_start_initial_user:true,can_start_login:f.active,password_saved:true,username:'demo',revision:'2'.repeat(64)};
          if (q.get('initial_setup_boot_id')===boot)
            return Response.json({...account,initial_setup_boot_id:boot,initial_setup_run_id:f.id});
          if (f.id && q.get('initial_user_run_id')===f.id && q.get('key')===board.key &&
              q.get('serial')===board.serial && q.get('connection_id')===board.connection_id)
            return Response.json({...account,initial_user_run_id:f.id,initial_user_boot_id:boot});
          return Response.json(account);
        }
        if (path==='/api/visual-case-run') {
          if (post) {
            f.posts++;
            f.body=JSON.parse(init.body);
            f.id=f.body.run_id;
            throw new TypeError('lost response');
          }
          if (q.get('serial')===board.serial) return Response.json({runs:f.id?[original()]:[],next:''});
          if (f.id && q.get('run_id')===f.id) {
            f.reads++;
            if (!f.posts || f.reads>1) return Response.json(original());
          }
          return Response.json({error:'暂不可读'},{status:404});
        }
        if (path==='/api/case-plans' && post && JSON.parse(init.body).action==='start') f.mutations.push(path);
        return inner(input,init);
      };
    },board,boot,task,id,setupTab);
  };
  const shot=async (area,name)=>{
    assert.ok(await run(area=>{
      const el=document.querySelector(area);
      el.scrollIntoView({block:'center'});
      return el.checkVisibility() && el.scrollWidth<=el.clientWidth+2;
    },area),name);
    if (saveScreenshot) await saveScreenshot('initial-user-'+name+'.png');
  };
  await install('',true);
  await open();
  await press('查看上次提交 · 1 块板');
  await waitText(report,'创建首个用户');
  await press('创建首个用户',report);
  const cancelButton='.initial-user .board-tests-actions button:not(.pri)';
  assert.ok(await run(selector=>{
    const el=document.querySelector(selector);
    return el.textContent==='取消' && el.checkVisibility() && !el.disabled && getComputedStyle(el).opacity==='1';
  },cancelButton));
  await click(cancelButton);
  await waitText(report,'创建首个用户');
  assert.ok(await evaluate('!document.querySelector(".initial-user").innerText.includes("确认在本板创建")'));
  assert.deepEqual(await evaluate('[initialDemo.posts,initialDemo.reads,initialDemo.mutations]'),[0,0,[]]);
  await press('创建首个用户',report);
  await size(390);
  await shot('.initial-user','confirm');
  await press('确认在本板创建',report);
  await waitText(report,'查询原运行');
  await shot('.initial-user','lost');
  const info=await evaluate('initialDemo');
  assert.match(info.id,/^[0-9a-f]{32}$/);
  assert.equal(info.posts,1);
  assert.equal(info.reads,1);
  assert.deepEqual(info.mutations,[]);
  assert.deepEqual(info.body,{...board,boot_id:boot,run_id:info.id,revision:'c'.repeat(64),login_account_revision:'2'.repeat(64),
    stage:'initial-user',desktop_transport:'usb'});
  await rpc('Page.reload');
  await until(()=>evaluate('typeof initialDemo==="undefined" && document.querySelectorAll(".dev").length===3'),'page refreshed');
  await install(info.id);
  await open();
  await press('查看上次提交 · 1 块板');
  await waitText(report,'首用户已就绪');
  await shot('.initial-user','ready');
  assert.ok(await evaluate('initialDemo.posts===0 && initialDemo.reads===1'));
  await reopen();
  await size(1380);
  assert.ok(await evaluate('!Object.keys(sessionStorage).some(k=>/first-user|visual-run/.test(k))'));
  await install(info.id);
  await run(key=>document.querySelector('[data-key="'+key+'"]').click(),board.key);
  await click('#b-board-tests');
  const v='#board-tests-visual-';
  await until(()=>evaluate('!!document.querySelector("#board-tests-visual-tab")'),'visual tab');
  await click(v+'tab');
  await until(()=>evaluate('!!document.querySelector("#board-tests-visual-history")'),'history toggle');
  await click(v+'history');
  await waitText(v+'history-list','创建首个用户');
  await click(v+'history-list button');
  const dialog='#board-tests-dialog';
  await waitText(dialog,'沿用此用户');
  await shot(v+'feedback','history');
  assert.ok(await evaluate('!document.querySelector("#board-tests-visual-feedback").innerText.includes('+JSON.stringify(boot)+')'));
  await run(()=>{initialDemo.active=false;});
  await press('沿用此用户',dialog);
  await waitText(dialog,'未能沿用');
  assert.ok(await evaluate('!Object.keys(sessionStorage).some(k=>k.startsWith("decklab-first-user:"))'));
  await run(()=>{initialDemo.active=true;});
  await press('沿用此用户',dialog);
  await waitText(dialog,'已选用此用户');
  await shot(v+'feedback','restored');
  await click('#case-plan-tab');
  for (const [suite,count] of [['login',4],['desktop',14],['check',1]]) {
    await press('Debian 发版自测');
    await waitText(root,'芯片与板载存储');
    await fieldValue('芯片与板载存储','K3');
    await fieldValue('测试阶段',suite);
    if (suite==='check') await fieldValue('检查范围','TX-4931');
    await waitText(root,'沿用本板刚创建的首用户');
    assert.ok(await evaluate('document.querySelector("#case-plan-editor .plan-step-config .plan-board input")?.checked'));
    assert.ok(!await evaluate('Array.from(document.querySelectorAll("#case-plan-editor select option")).some(o=>/TX-\\d+|GUI-\\d+/.test(o.textContent))'));
    if (suite==='login') await shot(root+' .plan-step-config','template');
    await press('生成计划草稿');
    await waitText(root,suite==='check'?'系统检查和清单外拼音专项':'发版清单 · 已选');
    await press('计划 JSON');
    const steps=await evaluate('JSON.parse(document.querySelector(\'#case-plan-editor [aria-label="计划 JSON"]\').value).steps');
    assert.equal(steps.filter(s=>s.kind==='visual').length,count);
    assert.ok(steps.every(s=>s.initial_user_run_id===(s.kind==='visual'?info.id:undefined)));
    await press('核对计划');
    await waitText(root,'可提交');
    await press('返回编辑');
  }
  assert.deepEqual(await evaluate('[initialDemo.posts,initialDemo.mutations,planFixture.start]'),[0,[],[]]);
  return {initialUser:true,lostReplyReadOnly:true,freshTabRestored:true,deniedBeforeRestore:true,previewGroups:3};
};
