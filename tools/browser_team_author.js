'use strict';
const assert = require('node:assert/strict');

// All shared writes and device actions stop at this fixture.
function fixture() {
  const raw = window.fetch.bind(window);
  const reply = data => Response.json(data);
  const base = {configured:true,personal:true};
  const projects = [{name:'研发板',code:'dev'},{name:'验证板',code:'test'}];
  const uuid = 'ace00000-0000-4000-8000-0000000000ab';
  const code = 'OS_UI_0012';
  const item = {case_code:code,case_id:81,name:'检查终端输出',execution_mode:'script',is_automated:true,
    automation_completed:false,level:'系统',domain:'基础功能',module:'桌面',submodule:'终端',
    prerequisite:'已安装终端',steps:[{command:'打印内容',expected:'内容正确'}],projects:['研发板'],review_status:0};
  const options = {levels:['系统'],domains:['基础功能'],modules:{桌面:['终端'],存储:['文件']},
    case_types:['功能'],priorities:['高'],projects,library_url:'https://example.test/case/caseinfo',
    verification_url:'https://example.test/case/aiscriptverify'};
  const results = {};
  const f = window.authorFixture = {writes:[],reads:[],starts:[],confirmations:[],item,options,uuid,code,accept:true};
  window.confirm = text => { f.confirmations.push(text); return f.accept; };
  window.fetch = async (input, init) => {
    const u = new URL(input instanceof Request ? input.url : input,location.href);
    if (u.pathname === '/api/tasks' && u.searchParams.get('limit') === '100') return reply({tasks:[]});
    if (u.pathname === '/api/board-test-cases') return reply({prefer_team:true,cases:[
      {kind:'shell',id:'one',name:'本地 Shell',script:'private-wrapper',commands:[{command:'echo ok',expected:'ok'}]},
      {kind:'builtin',id:'two',name:'本地内置',step_pairs:[{command:'观察输出',expected:'内容完整'}]}]});
    if (u.pathname === '/api/visual-case-catalog') return reply({cases:[
      {title:'本地桌面',id:'three',session:'desktop',steps:'打开图形终端',assertion:'出现终端',login_action:'private-login'}]});
    if (u.pathname === '/api/hardware' && u.searchParams.has('test_cases')) return reply({test_cases:[]});
    if (u.pathname === '/api/task-start') {
      f.starts.push(JSON.parse(init.body));
      return Response.json({ok:false,error:'模拟结束'},{status:409});
    }
    if (u.pathname !== '/api/team-test-cases') return raw(input,init);
    const params = Object.fromEntries(u.searchParams);
    if (init?.method === 'POST') {
      const body = JSON.parse(init.body);
      f.writes.push(body);
      const {action,request_id} = body;
      const receipt = results[request_id] = {action,request_id,state:'accepted',case_code:code};
      if (action === 'create') {
        Object.assign(item,{steps:body.steps,name:body.name,execution_mode:body.execution_mode,review_status:0});
        receipt.case_id = item.case_id;
        throw new TypeError('lost reply');
      }
      if (action === 'submit_review') {
        item.review_status = 1;
        return reply(Object.assign(receipt,{review_id:'9007199254740994',
          review_url:'https://example.test/case/casereview/review/9007199254740994'}));
      }
      if (action === 'submit_script') return reply(Object.assign(receipt,{verify_id:uuid,status:'queued'}));
      throw new Error(action);
    }
    if (params.view === 'groups') return reply({...base,groups:[]});
    const entry = {...base,...item,id:item.case_id,code,target:'board',automated:true,runnable:true,
      projects:f.oneProject ? projects.slice(1) : projects,project:f.oneProject ? 'test' : ''};
    if (params.view === 'detail') return reply({...base,mapped:true,case:entry});
    if (params.view !== 'authoring') return reply({...base,cases:[entry],total:1,page:1,page_size:20});
    f.reads.push(params);
    switch (params.action) {
      case 'options':
        if (f.slow) return new Promise(resolve => {
          f.finish = () => resolve(reply({...options,levels:['过期分类']}));
        });
        return reply(options);
      case 'receipt': {
        const saved = results[params.request_id];
        return reply(f.unknown ? {...saved,state:'unknown',message:'原提交结果待核对'} : saved);
      }
      case 'case': return reply({case:item,draft:f.draft,revision:'c'.repeat(64)});
      case 'reviewers': return reply({reviewers:[{username:'评审员',email:'demo@example.test'}]});
      case 'script': return reply({case_code:code,found:false,message:'尚无脚本'});
      case 'guide': return reply({guide:'输出结果标记和 JSON',commit:'b'.repeat(40)});
      case 'devices': return reply({page:1,page_size:20,total:2,devices:[
        {code:'room-01',name:'忙碌',available:false},{code:'room-02',name:'空闲',available:true}]});
      case 'verification': return reply({case_code:code,verify_id:uuid,terminal:true,status:'passed',
        merge_status:f.merge || 'pending',output:'验证输出 <test>',merge_commit:f.merge === 'merged' ? 'a'.repeat(40) : ''});
    }
    throw new Error(params.action);
  };
  window.q = selector => document.querySelector(selector);
  window.fill = (selector,value) => {
    const el = q(selector);
    el.value = value;
    el.dispatchEvent(new Event(el.tagName === 'SELECT' ? 'change' : 'input',{bubbles:true}));
  };
  window.press = text => {
    const button = Array.from(q('#team-author').querySelectorAll('button')).find(b => b.textContent.trim() === text);
    if (!button || button.disabled) throw new Error('button unavailable ' + text);
    button.click();
  };
}

module.exports = async function teamAuthor({evaluate, rpc, until, boardKey, saveScreenshot}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument',{source:'(' + fixture.toString() + ')()'});
  await rpc('Page.reload');
  const board = JSON.stringify('[data-key="' + boardKey + '"]');
  const ready = (condition,note) => until(() => evaluate(condition),note);
  const snap = async name => { if (saveScreenshot) await saveScreenshot('author-' + name + '.png'); };
  const fits = async () => assert.equal(await evaluate(`['#team-author','.ta-content','.ta-top','.ta-bottom']
    .every(s => q(s).scrollWidth <= q(s).clientWidth+1)`),true,'window fits screen');
  await ready(`!!window.q && !!q(${board})`,'demo station');
  await evaluate(`q(${board}).click(); q('#b-board-tests').click()`);
  await ready("q('#team-new')?.checkVisibility() && !!q('#board-tests-team-list button')",'default team tab');
  await snap('home');
  await evaluate("q('#team-new').click()");
  await ready("!!q('#team-author [name=name]')",'author form');
  await evaluate(`fill('#team-author [name=name]','检查终端输出');
    fill('[name=code_prefix]','os_ui');fill('#team-author [name=level]','系统');
    fill('[name=domain]','基础功能');fill('[name=module]','桌面');fill('[name=submodule]','终端');
    fill('#team-author [name=project]','dev');
    fill('#team-author [name=prerequisite]','已安装终端');
    fill('.ta-step [name=command]','在终端中显示一行文字'); fill('.ta-step [name=expected]','输出文字完整');
    press('＋ 添加步骤');
    fill('.ta-step:last-child [name=command]','打开终端'); fill('.ta-step:last-child [name=expected]','出现命令提示符');
    q('[aria-label="上移第 2 步"]').click(); press('上位机 Shell');`);
  await fits();
  await snap('create');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await fits();
  await snap('mobile');
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await ready("q('.ta-bottom .pri').textContent.includes('Create in TitanX')",'translated action');
  await fits();
  assert.equal(await evaluate("q('#team-author [name=name]').value"),'检查终端输出');
  await snap('mobile-en-dark');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate("press('复制需求给 TitanX AI');authorFixture.accept=false;press('在 TitanX 创建用例')");
  assert.equal(await evaluate('authorFixture.writes.length'),0);
  await evaluate("authorFixture.accept=true;press('在 TitanX 创建用例')");
  await ready("!!q('[name=review_name]') && !q('#team-author fieldset').disabled",'restored creation receipt');
  const first = await evaluate('authorFixture');
  assert.equal(first.writes.length,1);
  assert.equal(first.reads.filter(r => r.action === 'receipt' && r.request_id === first.writes[0].request_id).length,1);
  assert.deepEqual(first.writes[0].projects,['dev']);
  assert.equal(first.writes[0].steps[0].expected,'出现命令提示符');
  assert.equal(first.writes[0].code_prefix,'OS_UI');
  await evaluate("press('选择评审人')");
  await ready("!!q('[name=reviewers]')",'reviewer choices');
  await evaluate("fill('[name=reviewers]','demo@example.test')");
  await snap('review');
  await evaluate("press('提交评审')");
  await ready("!!q('[href*=casereview]') && !q('#team-author fieldset').disabled",'review submitted');
  assert.equal(await evaluate("q('[href*=casereview]').pathname.split('/').pop()"),'9007199254740994');
  await evaluate("authorFixture.item.review_status=2;press('刷新状态')");
  await ready("q('#team-author').textContent.includes('评审通过')",'approved');
  await evaluate("press('脚本与发布')");
  await ready("!!q('#team-author [name=script]') && !q('#team-author fieldset').disabled",'script editor');
  assert.equal(await evaluate("q('#team-author [name=target]').value"),'pc');
  await evaluate("press('查设备')");
  await ready("!!q('option[value=room-01]')",'room devices');
  assert.equal(await evaluate("q('option[value=room-01]').disabled"),true);
  const shell = '#!/bin/sh\n# @case.target pc\n# ##CASE_RESULT## fixture\n';
  await evaluate(`fill('[name=device_code]','room-02');fill('#team-author [name=script]',${JSON.stringify(shell)})`);
  await snap('script');
  await evaluate("press('提交脚本并验证')");
  await ready("!!q('.ta-result') && !q('#team-author fieldset').disabled",'script submitted');
  await evaluate("press('刷新本次验证')");
  await ready("q('.ta-result').textContent.includes('待合入')",'pending merge');
  assert.equal(await evaluate("q('.ta-result').textContent.includes('已合入')"),false);
  await evaluate("authorFixture.merge='merged';authorFixture.item.automation_completed=true;press('刷新本次验证')");
  await ready("q('.ta-result').textContent.includes('已合入') && !q('#team-author fieldset').disabled",'merge confirmed');
  await snap('merged');
  await rpc('Emulation.setDeviceMetricsOverride',{width:360,height:780,deviceScaleFactor:1,mobile:true});
  await evaluate("q('.ta-content').scrollTop=q('.ta-content').scrollHeight");
  await fits();
  await snap('merged-mobile');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  const after = await evaluate('authorFixture');
  assert.deepEqual(after.writes.map(x => x.action),['create','submit_review','submit_script']);
  assert.equal(new Set(after.writes.map(x => x.request_id)).size,3);
  assert.equal(after.writes[2].guide_commit,'b'.repeat(40));
  assert.equal(after.writes[2].script,shell);
  assert.equal(after.writes[2].device_code,'room-02');
  assert.deepEqual(after.reads.filter(r => r.action === 'verification').map(r => r.verify_id),[after.uuid,after.uuid]);
  assert.equal(await evaluate('JSON.stringify(sessionStorage).includes("##CASE_RESULT##")'),false);
  assert.equal(await evaluate("q('.ta-bottom .pri').textContent"),'查看团队用例');
  await evaluate("press('查看团队用例')");
  await ready("!!q('#board-tests-team-list button')",'updated list');
  await ready("!!q('.team-run-actions select')",'project selection');
  await evaluate(`authorFixture.draft={...authorFixture.item,name:'变更中的版本'};
    q('#board-tests-team-publish').click()`);
  await ready("!!q('.ta-grid main details') && !!q('[name=review_name]')",'new draft over an approved version');
  assert.equal(await evaluate("q('[name=review_name]').value"),'变更中的版本');
  assert.equal(await evaluate("q('.ta-grid main details').textContent.includes('检查终端输出')"),true);
  await evaluate("press('← 返回用例库');delete authorFixture.draft;q('#team-lookup').click()");
  assert.equal(await evaluate("q('#team-author [name=request_id]').value"),after.writes[2].request_id);
  await evaluate("press('查询回执')");
  await ready("q('.ta-result')?.textContent.includes(authorFixture.uuid) && !q('#team-author fieldset').disabled",
    'recovered original verification ID');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),'','receipt must not restore submitted source');
  await evaluate("press('← 返回用例库')");
  await ready("!!q('.team-run-actions select')",'back to the selected case');
  await evaluate("authorFixture.slow=true;q('#team-new').click()");
  await ready('!!authorFixture.finish','old options in flight');
  await evaluate(`press('← 返回用例库');authorFixture.slow=false;q('#team-new').click()`);
  await ready("!!q('#team-author [name=level]')",'new editor instance');
  await evaluate("authorFixture.finish()");
  assert.equal(await evaluate("q('#team-author [name=level]').textContent.includes('过期分类')"),false);
  for (const [i,title,mode,result] of [[0,'本地 Shell','板端 Shell','退出码为 0，串口输出包含「ok」'],
    [1,'本地内置','上位机 Shell','内容完整'],[2,'本地桌面','图形 AI','出现终端']]) {
    await evaluate("press('沿用本地步骤')");
    await ready("!!q('#team-author [name=template]')",'local templates');
    await evaluate(`fill('[name=template]','${i}')`);
    assert.deepEqual(await evaluate(`[q('#team-author [name=name]').value,q('.ta-modes [aria-pressed=true]').textContent,
      q('.ta-step [name=expected]').value,authorFixture.writes.length]`),[title,mode,result,3]);
  }
  await evaluate(`press('图形 AI');
    fill('#team-author [name=name]','检查图形终端');fill('[name=code_prefix]','UI');
    fill('#team-author [name=level]','系统');fill('[name=domain]','基础功能');
    fill('[name=module]','桌面');fill('[name=submodule]','终端');
    fill('.ta-step [name=command]','启动终端');fill('.ta-step [name=expected]','出现命令提示符')`);
  assert.equal(await evaluate("q('#team-author form').checkValidity()"),false,'visual prerequisite is required');
  await evaluate(`fill('#team-author [name=prerequisite]','已登录桌面');
    authorFixture.unknown=true;press('在 TitanX 创建用例')`);
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('原提交结果待核对')",'uncertain submission');
  assert.equal(await evaluate("q('#team-author fieldset').disabled"),true);
  await evaluate("authorFixture.unknown=false;press('查询原回执')");
  await ready("!!q('[name=review_name]') && !q('#team-author fieldset').disabled",'visual case receipt');
  assert.equal(await evaluate('authorFixture.writes.length'),4);
  assert.equal(await evaluate('authorFixture.writes[3].execution_mode'),'ai_visual');
  assert.equal(await evaluate('JSON.stringify(authorFixture.writes).includes("private-")'),false);
  assert.equal(await evaluate("!!q('.ta-top .is-tabs')"),false,'visual case has no script tab');
  await evaluate(`authorFixture.item.execution_mode='script';authorFixture.item.review_status=2;press('← 返回用例库')`);
  await ready("!!q('.team-run-actions select')",'plan project');
  assert.equal(await evaluate("q('.team-run-actions').checkValidity()"),false);
  await evaluate("fill('.team-run-actions [name=project]','test')");
  assert.equal(await evaluate("q('.team-run-actions').checkValidity()"),true);
  await evaluate("authorFixture.oneProject=true;q('#board-tests-team-list button').click()");
  await ready("q('.team-run-actions select')?.length===2",'single applicable project');
  assert.equal(await evaluate("q('.team-run-actions select').value"),'test');
  await evaluate("q('.team-run-actions').requestSubmit()");
  await ready('authorFixture.starts.length===1','run via TitanX');
  assert.equal(await evaluate('authorFixture.starts[0].project'),'test');
  return {titanx_author:true, lost_response_recovered:true, review:true, verify_merge:true, project:true,
    visual_author:true, uncertain_result:true, stale_editor_guard:true, draft_review:true, local_templates:true};
};
