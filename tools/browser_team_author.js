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
  const board = {code:'pc-demo:2',board_sn:'DEMO-0002',board_model:'K3',name:'开发工位',state:'idle',available:true,pc_shell:true};
  const boards = [board,
    {...board,code:'pc-demo:3',board_sn:'DEMO-0003',state:'busy',available:false,reason:'个人设备当前不空闲'},
    {...board,code:'pc-demo:4',board_sn:'DEMO-0004',pc_shell:false},
    {...board,code:'pc-demo:5',board_sn:'DEMO-0005',available:false,
      reason:'当前 TitanX 服务尚未支持个人设备验证，请升级服务或选择机房设备'}];
  const item = {case_code:code,case_id:81,name:'检查终端输出',execution_mode:'script',is_automated:true,
    automation_completed:false,level:'系统',domain:'基础功能',module:'桌面',submodule:'终端',
    prerequisite:'已安装终端',steps:[{command:'打印内容',expected:'内容正确'}],projects:['研发板'],review_status:0};
  const options = {levels:['系统'],domains:['基础功能'],modules:{桌面:['终端'],存储:['文件']},
    case_types:['功能'],priorities:['高'],projects,library_url:'https://example.test/case/caseinfo',
    verification_url:'https://example.test/case/aiscriptverify'};
  const results = {};
  const f = window.authorFixture = {writes:[],reads:[],starts:[],confirmations:[],item,options,uuid,code,accept:true,
    selfReview:{available:false,reason:'当前 TitanX 版本尚未开放自评。'},
    empty:true,batchStarts:[],checks:[],lookups:[]};
  function finishTeam(task, body) {
    const failed = body.serial === f.failFirst;
    task.state = failed ? 'failed' : 'completed';
    task.result.completed_rounds = body.rounds - Number(failed);
    task.result.recent_rounds = Array.from({length:body.rounds},(_,i) =>
      ({round:i+1,status:failed && !i ? 'failed' : 'passed',task_case_id:51}));
    if (body.rounds > 100) {
      task.result.total_rounds = body.rounds;
      task.result.recent_rounds = task.result.recent_rounds.slice(-20);
    }
    if (body.visual_sha256) {
      task.result.execution_mode = 'ai_visual';
      task.result.visual_sha256 = body.visual_sha256;
    } else {
      task.result.script_sha256 = body.script_sha256 || f.host.script_sha256;
      task.result.target = body.script_sha256 ? 'pc' : 'board';
    }
  }
  window.confirm = text => { f.confirmations.push(text); return f.accept; };
  window.fetch = async (input, init) => {
    const u = new URL(input instanceof Request ? input.url : input,location.href);
    // Demo mode suppresses the owner flag. Give only this isolated UI fixture
    // an owner response, keeping all case submissions and board tasks mocked.
    if (u.pathname === '/api/access') return reply({...await (await raw(input,init)).json(),
      board_recovery_authorized:!f.restricted,maintenance_browser_session:!!f.restricted});
    if (u.pathname === '/api/devices' && (f.empty || f.batch)) {
      // The preflight uses its own abort signal. Keep the simulated mismatch
      // out of the periodic directory refresh, including responses in flight.
      const rewired = f.rewired && !!init?.signal;
      const response = await raw(input,init);
      const data = await response.json();
      if (f.empty) data.devices = [];
      else {
        const sample = data.devices.find(d => d.alive);
        data.devices.push(
          ...[1,2].map(n=>({...sample,key:'interface-'+n,serial:'',busy:false,by_path:'port-'+n,port_alias:'DUT '+n,
            connection_id:rewired && n===1 ? 'changed' : 'wire-'+n,management_mode:'port'})),
          {...sample,key:'port-alias',serial:'PORT-0001',connection_id:'port-only',management_mode:'port'},
          {...sample,key:'no-connection',serial:'PORT-0002',connection_id:''},
          {...sample,key:'no-serial',serial:'',connection_id:'port-no-serial'});
        f.inventory = data.devices.filter(d => d.alive && d.serial && d.connection_id && d.management_mode !== 'port');
      }
      return reply(data);
    }
    if (u.pathname === '/api/tasks' && u.searchParams.get('limit') === '100') return reply({tasks:
      f.busy === u.searchParams.get('target_serial') ? [{kind:'team-plan',state:'running'}] : []});
    if (u.pathname === '/api/board-test-cases') return reply({prefer_team:true,cases:[
      {kind:'shell',id:'one',name:'本地 Shell',timeout:20,revision:2,script:'private-wrapper',commands:[{command:'echo ok',expected:'ok'}]},
      {kind:'builtin',id:'rtc-wake',name:'深度挂起与 RTC 唤醒',step_pairs:[{command:'观察输出',expected:'内容完整'}]},
      ...(!f.batch ? [{kind:'shell',id:'old',name:'离线脚本',script:'uname -r',commands:[]}] : []),
      ...(f.batch ? [{kind:'builtin',id:'reboot-aging',name:'软件重启老化'}] : [])]});
    if (u.pathname === '/api/visual-case-catalog') return reply({revision:'7'.repeat(64),can_edit:true,cases:[
      {title:'本地桌面',id:'three',session:'desktop',steps:'打开图形终端',assertion:'出现终端',login_action:'private-login'}]});
    if (u.pathname === '/api/hardware' && u.searchParams.has('test_cases')) {
      if (!f.batch) return reply({test_cases:[]});
      const serial = u.searchParams.get('serial');
      const index = f.inventory.findIndex(b => b.serial === serial && b.key === u.searchParams.get('key') &&
        b.connection_id === u.searchParams.get('connection_id'));
      if (index < 0 || f.noADB === serial) return reply({test_cases:[],test_cases_reason:'模拟 ADB 不可用'});
      return reply({test_cases:index ? ['rtc-wake'] : ['rtc-wake','reboot-aging'],
        test_case_connection:{usb_port:'1-' + (index+1),uart:'/dev/ttyS0'}});
    }
    if (f.batch && u.pathname === '/api/artifact-download' && u.searchParams.get('id').startsWith('local-log-')) {
      const target = u.searchParams.get('serial');
      return new Response(u.searchParams.get('id') === 'local-log-' + target ? 'console-' + target : 'wrong-board');
    }
    if (u.pathname === '/api/task-start') {
      if (f.batch) {
        const body = JSON.parse(init.body);
        f.batchStarts.push(body);
        if (body.kind === 'board-test' && !body.source) {
          const task = {id:'local-' + f.batchStarts.length,kind:body.kind,request_id:body.request_id,state:'completed',
            targets:[{serial:body.serial,connection_id:body.connection_id}],
            result:{case:body.case,case_revision:body.case_revision,completed_rounds:body.rounds,
              recent_rounds:[{round:body.rounds,status:'passed',serial_artifact_id:'local-log-' + body.serial}]}};
          results[body.request_id] = task;
          return reply({task});
        }
        if (body.kind === 'serial-command') {
          const matched = body.connection_id === 'wire-1';
          const task = {id:'local-' + body.connection_id,kind:body.kind,request_id:body.request_id,
            state:matched ? 'completed' : 'failed',targets:[{serial:'',connection_id:body.connection_id}],
            result:{serial_receipt:{state:'exited',local_case:{id:body.serial_case,revision:body.revision,
              steps:[{command:'echo ok',expected:'ok',exit_code:0,expected_matched:matched,stdout:matched ? 'ok' : 'wrong'}]}}}};
          results[body.request_id] = task;
          if (!matched) throw new TypeError('missing response');
          return reply({task});
        }
        if (body.serial === f.refuse) return Response.json({ok:false,error:'板卡正在维护'},{status:409});
        const task = {id:'run-' + f.batchStarts.length,kind:'team-plan',request_id:body.request_id,state:f.finished ? 'completed' : 'running',
          targets:[{serial:body.serial,connection_id:body.connection_id}],
          result:{source:'titanx',personal:true,platform_task_id:72,
            platform_device:'pc-demo:' + (f.inventory.findIndex(b => b.serial === body.serial) + 1),
            completed_rounds:f.finished ? body.rounds : 0}};
        if (f.finished) finishTeam(task,body);
        results[body.request_id] = task;
        if (body.serial === f.lost) throw new TypeError('lost batch receipt');
        return reply({task});
      }
      f.starts.push(JSON.parse(init.body));
      return Response.json({ok:false,error:'模拟结束'},{status:409});
    }
    if (f.batch && u.pathname === '/api/task') {
      const q = Object.fromEntries(u.searchParams);
      f.lookups.push(q);
      const task = results[q.request_id] || Object.values(results).find(row => row.id === q.id);
      if (!task || task.targets[0].serial !== q.serial || task.targets[0].connection_id !== q.connection_id)
        return Response.json({error:'原请求与设备不匹配'},{status:409});
      if (f.finished && task.kind === 'team-plan') {
        finishTeam(task,f.batchStarts.find(b=>b.request_id===task.request_id));
      }
      return reply({task});
    }
    if (f.batch && u.pathname === '/api/visual-login-account') return reply({configured:false});
    if (f.batch && u.pathname === '/api/visual-case-run') return reply({runs:[{state:'completed'}]});
    if (u.pathname !== '/api/team-test-cases') return raw(input,init);
    const params = Object.fromEntries(u.searchParams);
    if (init?.method === 'POST') {
      const body = JSON.parse(init.body);
      f.writes.push(body);
      const {action,request_id} = body;
      if (action === 'submit_script' && f.staleBoard) return Response.json({error:'板卡已更换，请重新选择'},{status:409});
      const receipt = results[request_id] = {action,request_id,state:'accepted',case_code:code};
      if (action === 'create') {
        receipt.effective = body.execution_mode === 'ai_visual';
        Object.assign(item,{steps:body.steps,name:body.name,execution_mode:body.execution_mode,review_status:receipt.effective ? 2 : 0});
        receipt.case_id = item.case_id;
        throw new TypeError('lost reply');
      }
      if (action === 'update') {
        if (body.revision !== (f.revision || 'c'.repeat(64)) || f.draft)
          return Response.json({error:'用例或草稿已变化'},{status:409});
        receipt.case_id = item.case_id;
        item.name = body.name;
        f.revision = 'a'.repeat(64);
        throw new TypeError('lost update response');
      }
      if (action === 'submit_review') {
        item.review_status = 1;
        return reply(Object.assign(receipt,{review_id:'9007199254740994',
          review_url:'https://example.test/case/casereview/review/9007199254740994'}));
      }
      if (action === 'self_review') {
        if (body.revision !== f.revision) return Response.json({error:'用例或草稿已变化'},{status:409});
        const id = String(9000 + f.writes.length);
        Object.assign(receipt,{case_id:item.case_id,revision:body.revision,decision:body.decision,
          reviewed_draft:!!f.draft,review_status:body.decision === 'pass' ? 2 : 3,
          review_id:id,review_url:'https://example.test/case/casereview/review/' + id});
        if (body.decision === 'pass' && f.draft) { Object.assign(item,f.draft); delete f.draft; }
        item.review_status = receipt.review_status;
        item.review_comment = body.comment || '';
        f.revision = (body.decision === 'pass' ? 'e' : 'd').repeat(64);
        if (f.lostReview) throw new TypeError('lost self-review reply');
        return reply(receipt);
      }
      if (action === 'submit_script') return reply(Object.assign(receipt,{verify_id:uuid,status:'queued'}));
      throw new Error(action);
    }
    const entry = {...base,...item,id:item.case_id,code,target:'board',automated:true,runnable:true,
      projects:f.oneProject ? projects.slice(1) : projects,project:f.oneProject ? 'test' : ''};
    if (params.view === 'detail') {
      if ('project' in params) throw new Error('list filter leaked into detail');
      const detail = {...base,mapped:true,case:{...entry,...f.host}};
      if (f.batch) {
        if (params.key) {
          f.checks.push(params);
          const slot = f.inventory.findIndex(b => b.serial === params.serial) + 1;
          detail.case.device_code = 'pc-demo:' + slot;
          detail.case.device_state = params.serial === f.remoteBusy ? 'busy' : 'idle';
          if (detail.case.execution_mode === 'ai_visual')
            detail.case.desktop_access = f.noDesktop === params.serial ? 'disabled' : 'allowed';
          if (params.serial === f.mismatch) detail.case.script_sha256 = '0'.repeat(64);
          if (params.serial === f.inactive) detail.case.effective = false;
          if (params.serial === f.unmapped) detail.mapped = false;
          if (params.serial === f.delayCheck) return new Promise(resolve => { f.finishCheck = () => resolve(reply(detail)); });
        } else {
          delete detail.mapped;
          delete detail.case.device_code;
          delete detail.case.pc_shell_access;
        }
      }
      return reply(detail);
    }
    if (params.view === 'round' && f.batch) {
      const task = Object.values(results).find(row => row.id === params.task_id);
      const board = f.inventory.find(b => b.serial === params.serial);
      const number = Number(params.round);
      const round = task?.result.total_rounds && number >= 1 && number <= task.result.total_rounds
        ? {round:number, status:'passed', task_case_id:51} : task?.result.recent_rounds.find(row => row.round === number);
      if (!board || !round || task.targets[0].serial !== board.serial || params.key !== board.key ||
        params.connection_id !== board.connection_id) return Response.json({error:'轮次或板卡不符'},{status:409});
      if (params.page_size) return reply({task_id:task.id,serial:params.serial,total_rounds:task.result.total_rounds,
        rounds:Array.from({length:Number(params.page_size)}, (_,i) => ({...round,round:number+i}))});
      const details = {round,logs:[params.serial + ' · run ' + round.round],plan_url:'https://example.test/task/taskdetail?id=72',
        commands:[{id:'one',kind:'ssh-command',command:'echo demo',exit_code:0,round:round.round}]};
      if (task.result.execution_mode) Object.assign(details,{execution_mode:'ai_visual',visual_sha256:task.result.visual_sha256});
      else Object.assign(details,{script_sha256:task.result.script_sha256,target:f.legacyTarget ? undefined : task.result.target});
      if (f.holdRound) return new Promise(resolve => { f.releaseRound = () => resolve(reply(details)); });
      return reply(details);
    }
    if (params.view === 'personal-logs' && f.batch) {
      f.logQuery = params;
      return reply({plan_id:params.plan_id,job_id:'run-1',cases:[],running:false,logs:['demo log ' + params.serial]});
    }
    if (params.view !== 'authoring') {
      f.list = params;
      return reply({...base,projects,project:params.project || 'test',cases:[entry],total:1,page:1,page_size:20});
    }
    f.reads.push(params);
    if (f.expireRead === params.action) {
      return Response.json({error:'authentication required',code:'unauthorized'},{status:401});
    }
    switch (params.action) {
      case 'options':
        if (f.slow) return new Promise(resolve => {
          f.finish = () => resolve(reply({...options,levels:['过期分类']}));
        });
        return reply(options);
      case 'receipt': {
        const saved = results[params.request_id];
        if (f.pendingReview) return reply({action:saved.action,request_id:saved.request_id,state:'pending'});
        if (f.mismatchedReview) return reply({...saved,revision:'f'.repeat(64)});
        return reply(f.unknown ? {...saved,state:'unknown',message:'原提交结果待核对'} : saved);
      }
      case 'case': return reply({case:item,draft:f.draft,revision:f.revision || 'c'.repeat(64),self_review:f.selfReview});
      case 'reviewers': return reply({reviewers:[{username:'评审员',email:'demo@example.test'}]});
      case 'script':
        if (f.delayScript) return new Promise(resolve => { f.releaseScript = () => resolve(reply(f.main)); });
        return reply(f.main || {case_code:code,found:false,message:'尚无脚本'});
      case 'guide': return reply({guide:'输出结果标记和 JSON',commit:'b'.repeat(40)});
      case 'devices': {
        if (params.source === 'personal' && !f.legacy) {
          const devices = boards.filter(d => d.board_sn.includes(params.query));
          const page = Number(params.page), size = f.paginate ? 2 : 20;
          const result = {source:'personal',page,page_size:size,total:devices.length,devices:devices.slice((page-1)*size,page*size)};
          if (f.delayBoards) return new Promise(resolve => { f.releaseBoards = () => resolve(reply(result)); });
          return reply(result);
        }
        return reply({page:1,page_size:20,total:2,devices:[
          {code:'room-01',name:'忙碌',available:false},{code:'room-02',name:'空闲',available:true}]});
      }
      case 'verification': return reply({case_code:code,verify_id:f.wrongRun ? 'different' : uuid,terminal:true,status:'passed',
        ...(f.merge === 'merged' && f.scriptSync && {script_sync:f.scriptSync,submitted_sha256:'a'.repeat(64),
          published_sha256:(f.scriptSync === 'ready' ? 'a' : 'b').repeat(64)}),
        runner:'adb',merge_status:f.merge || 'pending',output:'验证输出 <test>',merge_commit:f.merge === 'merged' ? 'a'.repeat(40) : ''});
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

async function selfReviews({evaluate,ready,rpc,snap,fits}) {
  const sent = "authorFixture.writes.filter(w=>w.action==='self_review')";
  const idle = "!q('#team-author fieldset').disabled";
  await evaluate(`authorFixture.draft={...authorFixture.item,name:'终端启动和命令回显',device_labels:['显示器'],
    test_environment:'桌面会话',special_firmware:true,remark:'使用默认配置',
    steps:[{command:'打开终端',expected:'可见命令提示符'},{command:'运行 echo ready',expected:'出现 ready'}]};
    authorFixture.revision='a'.repeat(64);authorFixture.selfReview={available:false,reason:'只能自评本人负责的用例和草稿。'};
    q('#board-tests-team-publish').click()`);
  await ready("q('.ta-grid aside')?.textContent.includes('只能自评本人') && " + idle,'ineligible case');
  assert.equal(await evaluate("!!q('[name=decision]') || !q('[name=review_name]')"),false);
  await evaluate("authorFixture.selfReview={available:true};press('刷新状态')");
  await ready("!!q('[name=decision]') && " + idle,'owner self-review');
  assert.match(await evaluate("q('.ta-definition').textContent"),/需要特殊固件.*显示器.*桌面会话.*使用默认配置/);
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled && !q('[name=decision]:checked')"),true,'no automatic decision');
  await evaluate("press('请他人评审');press('选择评审人')");
  await ready("!!q('[name=reviewers]') && " + idle,'formal review still available');
  await evaluate("fill('[name=reviewers]','demo@example.test');press('自己评审');q('[value=reject]').click();fill('[name=review_comment]','  ')");
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled && !q('[name=reviewers]')"),true,'reject needs reason');
  await evaluate("fill('[name=review_comment]','补充异常输出的预期');authorFixture.accept=false;press('提交自评')");
  assert.equal(await evaluate(sent + '.length'),0,'cancel did not review');
  assert.match(await evaluate('authorFixture.confirmations.at(-1)'),/OS_UI_0012.*待评审草稿.*不通过.*补充异常输出的预期.*保留/s);
  await fits();
  await snap('self-review');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await ready("q('.ta-grid aside').textContent.includes('Reason for rejection')",'English self-review');
  await evaluate("q('.ta-grid aside').scrollIntoView({block:'end'})");
  await fits();
  await snap('self-review-mobile-en');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate("authorFixture.accept=true;authorFixture.revision='b'.repeat(64);press('提交自评')");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('用例或草稿已变化') && " + idle,'stale draft');
  assert.equal(await evaluate("!!q('[name=decision]')"),false,'stale decision removed');
  await evaluate("press('刷新状态')");
  await ready("!!q('[name=decision]') && " + idle,'new draft revision');
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled && !q('[name=review_comment]').value"),true);
  await evaluate("q('[value=reject]').click();fill('[name=review_comment]','补充异常输出的预期');press('提交自评')");
  await ready("q('.ta-bottom')?.textContent.includes('自评不通过，草稿已保留') && " + idle,'rejection recorded');
  assert.equal(await evaluate("!!q('.ta-grid main details') && !!q('[href*=casereview]') && !q('[name=decision]:checked')"),true);
  await evaluate("authorFixture.lostReview=authorFixture.pendingReview=true;q('[value=pass]').click();press('提交自评')");
  await ready("q('.ta-bottom button')?.textContent==='查询原回执' && !q('.ta-bottom button').disabled",'pending after lost reply');
  assert.match(await evaluate('authorFixture.confirmations.at(-1)'),/待评审草稿.*通过.*替换当前版本/s);
  await evaluate("authorFixture.pendingReview=false;authorFixture.mismatchedReview=true;press('查询原回执')");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('回执不匹配')",'mismatched revision');
  assert.equal(await evaluate("q('#team-author fieldset').disabled"),true,'block duplicate after mismatch');
  await evaluate("authorFixture.mismatchedReview=false;press('查询原回执')");
  await ready("q('.ta-bottom')?.textContent.includes('自评通过，草稿已生效') && " + idle,'applied draft');
  assert.equal(await evaluate("q('.ta-grid main h3').textContent==='终端启动和命令回显' && !q('.ta-grid main details') && !q('[name=decision]')"),true);
  const writes = await evaluate(sent);
  assert.deepEqual(writes.map(w=>[w.revision,w.decision,w.comment]),[
    ['a'.repeat(64),'reject','补充异常输出的预期'],['b'.repeat(64),'reject','补充异常输出的预期'],['d'.repeat(64),'pass',undefined]]);
  assert.equal(writes.some(w=>'reviewers' in w || 'review_name' in w),false);
  assert.equal(await evaluate("JSON.stringify(sessionStorage).includes('补充异常输出的预期')"),false);
  await evaluate("press('← 返回用例库');q('#team-lookup').click();press('查询回执')");
  await ready("q('.ta-bottom')?.textContent.includes('自评通过，草稿已生效') && " + idle,'reopened self-review receipt');
  assert.equal(await evaluate(sent + '.length'),3,'receipt lookup never repeats writes');
  await evaluate("press('← 返回用例库')");
  await ready("!!q('.team-run-actions select')",'return after self-review');
}

async function stationRuns({evaluate,ready,rpc,snap,digest}) {
  await evaluate("authorFixture.batch=true;authorFixture.host.review_status=3;q('#board-tests-team-tab').click()");
  await ready('!!authorFixture.inventory','fresh station board list');
  await ready("!!q('#team-open-station')",'switch from current board to workstation');
  await evaluate("q('#team-open-station').click()");
  await ready("!!q('#board-tests-team-list button')",'all team cases');
  const open = async () => {
    await evaluate("q('#board-tests-team-list button').click()");
    await ready("!!q('#team-view-host-script') && !!q('.team-targets')",'workstation host test');
    await evaluate("q('#team-view-host-script').click()");
    await ready("!!q('.team-host-script pre')",'matching host script');
  };
  await evaluate("authorFixture.host.target='unverified';q('#board-tests-team-list button').click()");
  await ready("!!q('#team-refresh-script')",'pending script index');
  assert.equal(await evaluate("!!q('.team-run-actions') || !!q('#team-view-host-script')"),false);
  await evaluate("authorFixture.host.target='pc';q('#team-refresh-script').click()");
  await ready("!!q('#team-view-host-script') && !!q('.team-targets')",'published script becomes available');
  assert.equal(await evaluate("q('#board-tests-team-detail .case-title span').textContent"),'已生效',
    'a rejected review does not erase an active host version');
  assert.equal(await evaluate("authorFixture.batchStarts.length"),0,'recheck is read-only');
  assert.equal(await evaluate("!!q('.team-targets input:checked')"),false,'recheck has no implicit targets');
  await evaluate("q('#team-view-host-script').click()");
  await ready("!!q('.team-host-script pre')",'matching host script after recheck');
  const input = '.team-targets input';
  const selected = await evaluate(`Array.from(document.querySelectorAll('${input}'),n=>n.value)`);
  assert.equal(selected.length,2,'only registered live boards');
  assert.deepEqual(selected,await evaluate('authorFixture.inventory.map(b=>b.serial)'));
  assert.equal(await evaluate("q('.team-run-actions .pri').disabled"),true,'no implicit target');
  const all = "q('.team-targets .ta-state:last-of-type button').click();fill('.team-run-actions [name=rounds]','2');";
  const submit = "q('.team-run-actions').requestSubmit();";
  await evaluate(all + "authorFixture.delayCheck=authorFixture.inventory[0].serial;" + submit + submit);
  await ready("!!authorFixture.finishCheck && authorFixture.checks.length===2",'exactly one preflight');
  await open();
  await evaluate("authorFixture.delayCheck='';authorFixture.finishCheck()");
  assert.equal(await evaluate("authorFixture.batchStarts.length"),0,'stale preflight cannot dispatch');
  await evaluate(all + "authorFixture.inactive=authorFixture.inventory[1].serial;" + submit);
  await ready("q('.team-targets')?.textContent.includes('尚未生效')",'per-board activation is rechecked');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),0,'an inactive host script blocks the whole batch');
  await evaluate("authorFixture.inactive='';authorFixture.mismatch=authorFixture.inventory[1].serial;authorFixture.busy=authorFixture.inventory[0].serial;" + submit);
  await ready("q('.team-targets')?.textContent.includes('未下发任何任务')",'all-or-nothing preflight');
  assert.equal(await evaluate("q('.team-targets').textContent.includes('版本已变化') && q('.team-targets').textContent.includes('正在执行')"),true);
  assert.equal(await evaluate('authorFixture.batchStarts.length'),0);
  await snap('batch-blocked');
  await evaluate("authorFixture.mismatch=authorFixture.busy='';authorFixture.remoteBusy=authorFixture.inventory[0].serial;" + submit);
  await ready("q('.team-targets')?.textContent.includes('正被占用')",'remote board busy');
  assert.equal(await evaluate("authorFixture.batchStarts.length"),0,'busy TitanX board blocks batch');
  await evaluate("authorFixture.remoteBusy='';fill('.team-run-actions [name=rounds]','1000');authorFixture.accept=false;sessionStorage.setItem('decklab-visual-run:' + " +
    "authorFixture.inventory[0].serial,'previous-visual-run');" + submit);
  await ready("!q('.team-targets').disabled",'cancel preflight');
  const prompt = await evaluate("authorFixture.confirmations.at(-1)");
  for (const value of [digest,...selected,'pc-demo:1','pc-demo:2','1000 轮','不在沙箱内']) assert.ok(prompt.includes(value),value);
  assert.equal(await evaluate("authorFixture.batchStarts.length"),0,'cancelled batch');
  await snap('batch-host');
  await evaluate("authorFixture.accept=true;fill('.team-run-actions [name=rounds]','500');authorFixture.refuse=authorFixture.inventory[1].serial;" +
    "authorFixture.lost=authorFixture.inventory[0].serial;" + submit + submit);
  await ready("q('#team-batch-boards')?.textContent.includes('未下发') && q('#team-batch-boards').textContent.includes('执行中')",'mixed results');
  const sent = await evaluate('authorFixture.batchStarts');
  assert.equal(sent.length,2);
  assert.equal(new Set(sent.map(item => item.request_id)).size,2);
  const inventory = await evaluate('authorFixture.inventory');
  for (const body of sent) {
    const b = inventory.find(row => row.serial === body.serial);
    assert.deepEqual([body.key,body.connection_id,body.script_sha256,body.project,body.rounds],
      [b.key,b.connection_id,digest,'test',500]);
  }
  assert.ok(await evaluate('authorFixture.lookups.some(q=>q.request_id===authorFixture.batchStarts[0].request_id)'));
  await evaluate("q('#team-batch-boards li:nth-child(2) button').click()");
  assert.ok(await evaluate("q('#team-batch-result').textContent.includes('板卡正在维护')"));
  await snap('batch-results');
  await evaluate("authorFixture.finished=true;q('#team-batch-boards li:first-child button').click()");
  await ready("q('#team-batch-result')?.textContent.includes('500 / 500')",'per-board progress');
  const roundLog = "q('#batch-tests-inspector')?.textContent";
  await ready(roundLog + ".includes(authorFixture.inventory[0].serial+' · run 500')",'latest host round by default');
  assert.equal(await evaluate(roundLog + ".includes('上传脚本 · 无匹配回执')"),false);
  assert.equal(await evaluate(roundLog + ".includes('上位机 Shell · SHA-256 " + digest + "')"),true);
  assert.ok(await evaluate("q('#batch-tests-command-results a')?.href.endsWith('id=72&taskCaseId=51')"));
  assert.equal(await evaluate("q('#batch-tests-rounds [aria-pressed=true]').dataset.round"),'500');
  await evaluate("fill('#batch-tests-rounds [name=round]','1');q('#batch-tests-rounds form').requestSubmit()");
  await ready("!!q('#batch-tests-rounds [data-round=\"1\"]')",'first page of a long host plan');
  await evaluate("q('#batch-tests-rounds [data-round=\"1\"]').click()");
  await ready(roundLog + ".includes(authorFixture.inventory[0].serial+' · run 1')",'select first host round');
  assert.equal(await evaluate("q('#batch-tests-rounds [aria-pressed=true]').dataset.round"),'1');
  await snap('batch-round');
  await evaluate("q('#team-batch-result .ta-row button:last-child').click()");
  await ready("q('#team-batch-logs')?.textContent.includes('demo log')",'scoped batch log');
  assert.deepEqual(await evaluate('[authorFixture.logQuery.serial,authorFixture.logQuery.task_id]'),[selected[0],'run-1']);
  await snap('batch-log');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await ready("q('#team-batch-boards').textContent.includes('Not dispatched')",'translated batch status');
  assert.equal(await evaluate("q('#board-tests-dialog').scrollWidth <= q('#board-tests-dialog').clientWidth + 1"),true,'batch fits screen');
  await snap('batch-mobile');
  await evaluate("authorFixture.holdRound=true;q('#batch-tests-rounds [data-round=\"2\"]').click()");
  await ready('!!authorFixture.releaseRound','delayed round');
  await evaluate("q('#team-batch-boards li:nth-child(2) button').click();authorFixture.holdRound=false;authorFixture.releaseRound()");
  assert.equal(await evaluate("q('#team-batch-logs').textContent"),'','switching boards resets logs');
  assert.equal(await evaluate("q('#batch-tests-local').hidden && !q('#batch-tests-command-results').textContent"),true,
    'late round cannot replace another board');
  assert.equal(await evaluate("authorFixture.batchStarts.length"),2,'lost replies never reissued');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate("authorFixture.refuse=authorFixture.lost='';authorFixture.host={target:'board',script_sha256:'e'.repeat(64)};" +
    "q('#board-tests-team-tab').click();q('#board-tests-team-list button').click()");
  await ready("!!q('.team-targets input') && !q('#team-view-host-script')",'board script batch');
  await evaluate("authorFixture.failFirst=authorFixture.inventory[0].serial;" + all + submit);
  await ready("authorFixture.batchStarts.length===4 && q('#team-batch-result').textContent.includes('失败')",'board dispatch');
  await ready(roundLog + ".includes(authorFixture.inventory[0].serial+' · run 1')",'earliest problem first');
  assert.equal(await evaluate(roundLog + ".includes('板端 Shell · SHA-256')"),true);
  assert.equal(await evaluate(roundLog + ".includes('上传脚本 · 无匹配回执')"),true);
  await evaluate("authorFixture.failFirst='';authorFixture.legacyTarget=true;q('#team-batch-boards li:nth-child(2) button').click()");
  await ready(roundLog + ".includes(authorFixture.inventory[1].serial+' · run 2')",'switch to passed board round');
  assert.equal(await evaluate(roundLog + ".includes('未记录执行位置')"),true);
  assert.equal(await evaluate(roundLog + ".includes('上传脚本 · 无匹配回执')"),false);
  await evaluate("authorFixture.legacyTarget=false");
  assert.equal(await evaluate("authorFixture.batchStarts.slice(2).every(b=>!('script_sha256' in b || 'visual_sha256' in b))"),true);
  await evaluate("authorFixture.noDesktop=authorFixture.inventory[0].serial;authorFixture.host={target:'desktop'," +
    "execution_mode:'ai_visual',review_status:2,reviewed:true,visual_sha256:'f'.repeat(64)};" +
    "q('#board-tests-team-tab').click();q('#board-tests-team-list button').click()");
  const compare = "q('#board-tests-team-local-visual')";
  await ready(compare + "?.disabled === true",'graphical test needs one board for DeckLab');
  await evaluate("q('.team-targets input').click()");
  await ready("!" + compare + ".disabled",'same reviewed definition for both engines');
  await evaluate(compare + ".click()");
  await ready("q('.team-targets')?.textContent.includes('请重新核对')",'denied desktop is rechecked before local preview');
  await evaluate("authorFixture.host.visual_sha256='c'.repeat(64);authorFixture.noDesktop='';" + compare + ".click()");
  await ready("q('.team-targets')?.textContent.includes('请重新核对')",'changed version blocks local preview');
  await evaluate("authorFixture.host.visual_sha256='f'.repeat(64);"+compare + ".click()");
  await ready("q('#board-tests-visual-case')?.value === 'TX-81' && q('#board-tests-visual-stage').value === 'team'",
    'workstation opens the selected board in DeckLab');
  assert.ok(await evaluate("q('#board-tests-board').textContent.includes(authorFixture.inventory[0].serial)"));
  assert.equal(await evaluate('authorFixture.batchStarts.length'),4,'local preview cannot submit a TitanX plan');
  await snap('single-board-comparison');
  await evaluate("authorFixture.noDesktop=authorFixture.inventory[0].serial;q('#board-tests-team-tab').click()");
  await ready("!!q('#board-tests-team-list button')",'return to catalogue');
  await evaluate("q('#board-tests-team-list button').click()");
  await ready("!!q('.team-targets input')",'graphical test batch');
  await evaluate(all);
  assert.equal(await evaluate(compare + ".disabled"),true,'multi-board plans stay on TitanX');
  await evaluate(submit);
  await ready("q('.team-targets')?.textContent.includes('允许 Agent 使用桌面')",'every board must authorize desktop');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),4);
  await evaluate("authorFixture.noDesktop='';" + submit);
  await ready("authorFixture.batchStarts.length===6 && q('#team-batch-result').textContent.includes('已完成')",'visual dispatch');
  assert.equal(await evaluate("authorFixture.batchStarts.slice(4).every(b=>b.visual_sha256==='f'.repeat(64) && !('script_sha256' in b))"),true);
  await ready(roundLog + ".includes('图形用例执行日志')",'graphical round with replay link');
  assert.ok(await evaluate("q('#batch-tests-command-results a')?.href.endsWith('id=72&taskCaseId=51')"));
  await snap('batch-visual');
  await evaluate("q('#board-tests-catalogue-tab').click();q('#board-tests-local-tab').click()");
  await ready("q('#board-tests-serial-tab')?.checkVisibility()", 'serial is a route on a local Shell definition');
  await evaluate("q('#board-tests-serial-tab').click()");
  await ready("!!q('#serial-case-run') && document.querySelectorAll('[name=target_connection]').length === 2",'select serial interfaces');
  assert.equal(await evaluate("q('#board-tests-case').options.length"),3,'switching the route does not fork the catalogue');
  assert.equal(await evaluate("q('#board-tests-local .case-route').textContent.includes('串口') && !q('#board-tests-local .case-route').textContent.includes('ADB')"),true);
  assert.equal(await evaluate("q('#serial-case-run').disabled && !q('#board-tests-case-rules').textContent.includes('root')"),true);
  await evaluate("q('#board-tests-local .team-targets .ta-state:last-of-type button').click();authorFixture.rewired=true;q('#serial-case-run').click()");
  await ready("q('#board-tests-local').textContent.includes('接口连接已变化')",'stale interface blocks all targets');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),6);
  await evaluate("authorFixture.rewired=false;q('#serial-case-run').click();q('#serial-case-run').click()");
  await ready("!!q('.serial-case-steps') && authorFixture.batchStarts.length===8 && q('#team-batch-boards').textContent.includes('失败')",
    'independent serial results with one recovered reply').catch(async error=>{
      const state=await evaluate(`({count:authorFixture.batchStarts.length,serial:authorFixture.batchStarts.slice(6),lookups:authorFixture.lookups.slice(-2),result:q('#team-batch-result')?.textContent.slice(0,360),active:q('#board-tests-local')?.textContent.slice(0,380)})`);
      console.error('serial fixture', state);
      throw error;
    });
  const serial = await evaluate('authorFixture.batchStarts.slice(6)');
  for (const [index,task] of serial.entries()) {
    assert.equal(task.kind,'serial-command');
    assert.equal(task.serial,'');
    assert.equal(task.key,'interface-' + (index+1));
    assert.equal(task.connection_id,'wire-' + (index+1));
    assert.equal(task.serial_case,'one');
    assert.equal(task.revision,2);
    assert.ok(!('source' in task || 'command' in task || 'execution_lease' in task));
  }
  assert.equal(await evaluate("q('.serial-case-steps').textContent.includes('已找到')"),true);
  await evaluate("q('#team-batch-boards li:nth-child(2) button').click()");
  assert.equal(await evaluate("q('.serial-case-steps').textContent.includes('未找到') && q('.serial-case-steps').textContent.includes('wrong')"),true);
  await snap('serial-results');
  await evaluate("q('#board-tests-catalogue-tab').click()");
  await ready("q('#serial-case-run')?.checkVisibility()", 'return to the chosen route');
  await snap('serial-ports');
  // Reopening the page while a submit was in flight preserves only the request ID.
  // A different attachment cannot clear it. Reconciling a receipt never resubmits.
  const pendingKey = 'decklab-serial-case:wire-1';
  await evaluate("q('input[name=target_connection][value=wire-1]:not(:checked)')?.click();" +
    "sessionStorage.setItem('" + pendingKey + "',authorFixture.batchStarts[7].request_id);q('#serial-case-run').click()");
  await ready("q('#board-tests-local').textContent.includes('原请求与设备不匹配')",'pending request belongs to another port');
  assert.equal(await evaluate("sessionStorage.getItem('" + pendingKey + "')"),serial[1].request_id);
  await evaluate("sessionStorage.setItem('" + pendingKey + "',authorFixture.batchStarts[6].request_id);q('#serial-case-run').click()");
  await ready("q('#board-tests-local').textContent.includes('已查到原请求')",'pending serial request lookup after reload');
  assert.equal(await evaluate("sessionStorage.getItem('" + pendingKey + "')"),null);
  assert.equal(await evaluate('authorFixture.batchStarts.length'),8);
  const reads = await evaluate('authorFixture.reads.length');
  await evaluate("q('#board-tests-adb-route').click()");
  await ready("!!q('#local-board-run') && q('#board-tests-case').options.length===3",'local board cases');
  const localAll = "q('#board-tests-local .team-targets .ta-state:last-of-type button').click();";
  const localRun = "q('#local-board-run').click()";
  assert.deepEqual(await evaluate("Array.from(q('#board-tests-local').querySelectorAll('input[name=target_serial]'),b=>b.value)"),selected);
  await evaluate(localAll + "fill('#local-board-rounds','3');authorFixture.noADB=authorFixture.inventory[1].serial;" + localRun);
  await ready("q('#board-tests-local').textContent.includes('模拟 ADB 不可用')",'every board must pass local checks');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),8);
  await evaluate("authorFixture.noADB='';authorFixture.busy=authorFixture.inventory[0].serial;" + localRun);
  await ready("q('#board-tests-local').textContent.includes('正在执行或等待恢复')",'local jobs respect busy boards');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),8);
  await evaluate("authorFixture.busy='';authorFixture.accept=false;" + localRun);
  await ready("authorFixture.confirmations.at(-1).includes('3 轮')",'root and board confirmation');
  assert.ok(await evaluate("authorFixture.confirmations.at(-1).includes('root')"));
  assert.equal(await evaluate('authorFixture.batchStarts.length'),8);
  await snap('local-boards');
  await evaluate("authorFixture.accept=true;" + localRun);
  await ready("authorFixture.batchStarts.length===10 && q('#batch-tests-log').textContent==='console-' + authorFixture.inventory[0].serial",
    'local board round log');
  const local = await evaluate('authorFixture.batchStarts.slice(8)');
  assert.deepEqual(local.map(r=>r.serial),selected);
  assert.ok(local.every(b=>b.kind==='board-test' && b.case==='one' && b.case_revision===2 && b.rounds===3 &&
    b.key && b.connection_id && !('source' in b || 'command' in b || 'serial_case' in b)));
  assert.equal(new Set(local.map(r=>r.request_id)).size,2);
  await evaluate("q('#team-batch-boards li:nth-child(2) button').click()");
  await ready("q('#batch-tests-log').textContent==='console-' + authorFixture.inventory[1].serial",'board-specific round log');
  await snap('local-results');
  await evaluate("q('#board-tests-local-tab').click();fill('#board-tests-case','reboot-aging');" + localAll + localRun);
  await ready("q('#board-tests-local').textContent.includes('当前板卡尚未配置此用例')",'reboot prerequisites');
  assert.equal(await evaluate('authorFixture.batchStarts.length'),10);
  await evaluate("fill('#board-tests-case','rtc-wake');" + localAll + localRun);
  await ready("authorFixture.batchStarts.length===12 && q('#team-batch-result').textContent.includes('已完成')",'local RTC dispatch');
  assert.ok(await evaluate("authorFixture.batchStarts.slice(10).every(b=>b.case==='rtc-wake' && !('source' in b || 'case_revision' in b))"));
  assert.equal(await evaluate('authorFixture.reads.length'),reads,'local execution never calls TitanX');
  await evaluate("q('#board-tests-team-tab').click()");
  await ready("!!q('#board-tests-team-list button')",'return to TitanX');
  await evaluate("authorFixture.restricted=true;document.dispatchEvent(new Event('visibilitychange'))");
  await ready("!q('#b-station-cases') && !q('#board-tests-dialog').open",'permission change clears station workspace');
}

module.exports = async function teamAuthor({evaluate, rpc, until, boardKey, serial, saveScreenshot}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument',{source:'(' + fixture.toString() + ')()'});
  await rpc('Page.reload');
  const board = JSON.stringify('[data-key="' + boardKey + '"]');
  const ready = (condition,note) => until(() => evaluate(condition),note);
  const snap = async name => { if (saveScreenshot) await saveScreenshot('author-' + name + '.png'); };
  const fits = async () => assert.equal(await evaluate(`['#team-author','.ta-content','.ta-top','.ta-bottom']
    .every(s => q(s).scrollWidth <= q(s).clientWidth+1)`),true,'window fits screen');
  await ready("!!window.q && !!q('#b-station-cases')",'station owner entry');
  await evaluate("q('#b-station-cases').click()");
  await ready("!!q('#board-tests-team-list button') && !!q('#team-new')",'station catalogue without a board');
  await evaluate("q('#board-tests-team-list button').click()");
  await ready("q('.team-targets')?.textContent.includes('没有在线')",'read-only browsing without a board');
  await evaluate("q('#team-new').click();q('#case-start-ai').click()");
  await ready("q('#board-tests-visual-editor [name=title]')?.checkVisibility()",'write AI steps without a board');
  await snap('offline-ai');
  await evaluate("q('#board-tests-visual-cancel').click();q('#board-tests-team-tab').click()");
  await ready("q('#team-new')?.checkVisibility() && !!q('#board-tests-team-list button')",'return to station catalogue');
  await evaluate("q('#team-new').click();q('#case-start-pc').click()");
  await ready("q('#case-local-script')?.checkVisibility()",'host editor without a board');
  assert.equal(await evaluate("q('#case-local-script').placeholder.includes('@case.target pc')"),true);
  await evaluate("q('#board-tests-hide-case').click()");
  assert.equal(await evaluate('authorFixture.writes.length'),0);
  await evaluate("q('#board-tests-close').click();authorFixture.empty=false");
  await ready(`!!q(${board})`,'demo station');
  await evaluate(`q(${board}).click(); q('#b-board-tests').click()`);
  await ready("q('#team-new')?.checkVisibility() && !!q('#board-tests-team-list button')",'default team tab');
  assert.equal(await evaluate("q('#board-tests-team-project-filter').value"),'test');
  await snap('home');
  assert.equal(await evaluate("!!q('#team-ai-access')"), false, 'authoring uses the existing station grant');
  await evaluate("q('#team-lookup').click();fill('#team-author [name=case_code]','WRONG');press('打开用例')");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('编号或版本不匹配') && !q('#team-author fieldset').disabled",
    'a mismatched case code stays editable');
  assert.equal(await evaluate("q('#team-author [name=case_code]').value"),'WRONG');
  await evaluate("fill('#team-author [name=case_code]',authorFixture.code);press('打开用例')");
  await ready("!!q('[name=review_name]') && !q('#team-author fieldset').disabled",'correct the code without leaving lookup');
  await evaluate("press('← 返回用例库')");
  assert.deepEqual(await evaluate("[q('#board-tests-team-project-filter').value,authorFixture.writes.length]"),
    ['test',0],'read-only code lookup does not change the catalogue filter');
  await evaluate("q('#team-new').click()");
  await snap('choose');
  await evaluate("q('#case-start-team').click()");
  await ready("!!q('#team-author [name=name]')",'author form');
  await evaluate(`fill('#team-author [name=name]','检查终端输出');
    fill('[name=code_prefix]','os_ui');fill('#team-author [name=level]','系统');
    fill('[name=domain]','基础功能');fill('[name=module]','桌面');fill('[name=submodule]','终端');
    fill('#team-author [name=project]','dev');
    fill('#team-author [name=prerequisite]','已安装终端');
    fill('.ta-step [name=command]','在终端中显示一行文字'); fill('.ta-step [name=expected]','输出文字完整');
    press('＋ 添加步骤');
    fill('.ta-step:last-child [name=command]','打开终端'); fill('.ta-step:last-child [name=expected]','出现命令提示符');
    q('[aria-label="上移第 2 步"]').click(); press('上位机脚本');`);
  const originalDraft = '#!/bin/sh\n# @case.target pc\n# before-creation\ncase-cli exec --channel uart -- \'uname -r\'\n';
  await evaluate(`fill('#team-author [name=script]',${JSON.stringify(originalDraft)});q('.ta-content').scrollTop=0`);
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
  await evaluate("authorFixture.expireRead='receipt';authorFixture.accept=true;press('在 TitanX 创建用例')");
  await ready("!!q('.ta-bottom [href=\"/login\"]') && q('.ta-bottom').textContent.includes('查询原回执')",
    'session expired during recovery of a lost creation response');
  assert.equal(await evaluate("q('#team-author fieldset').disabled"),true);
  await evaluate("authorFixture.expireRead='';press('查询原回执')");
  await ready("q('#team-author [name=script]')?.value.includes('before-creation') && !q('#team-author fieldset').disabled",'restored unsent script');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),originalDraft);
  await evaluate("press('用例评审')");
  await ready("!!q('[name=review_name]') && !q('#team-author fieldset').disabled",'restored creation receipt');
  const first = await evaluate('authorFixture');
  assert.equal(first.writes.length,1);
  assert.ok(!('script' in first.writes[0]) && !JSON.stringify(first.writes).includes('before-creation'),'script must wait for separate verification');
  assert.equal(first.reads.filter(r => r.action === 'receipt' && r.request_id === first.writes[0].request_id).length,2);
  assert.deepEqual(first.writes[0].projects,['dev']);
  assert.equal(first.writes[0].steps[0].expected,'出现命令提示符');
  assert.equal(first.writes[0].code_prefix,'OS_UI');
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('批量评审')"),true);
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('尚未开放自评') && !q('[name=decision]')"),true);
  await evaluate("press('选择评审人')");
  await ready("!!q('[name=reviewers]')",'reviewer choices');
  await evaluate("fill('[name=reviewers]','demo@example.test')");
  await snap('review');
  await evaluate("press('提交评审')");
  await ready("!!q('[href*=casereview]') && !q('#team-author fieldset').disabled",'review submitted');
  assert.equal(await evaluate("q('[href*=casereview]').pathname.split('/').pop()"),'9007199254740994');
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('指定评审人')"),true);
  await evaluate("authorFixture.item.review_status=2;press('刷新状态')");
  await ready("q('#team-author').textContent.includes('评审通过')",'approved');
  await evaluate("press('脚本与发布')");
  await ready("!!q('#team-author [name=script]') && !q('#team-author fieldset').disabled",'script editor');
  assert.equal(await evaluate("q('#team-author [name=target]').value"),'pc');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),originalDraft);
  await evaluate("fill('#team-author [name=script]','')");
  const shell = '#!/bin/sh\n# @case.target pc\n# ##CASE_RESULT## fixture\n';
  const radios = "Array.from(document.querySelectorAll('.ta-boards input'))";
  await ready(radios + '.length===4','personal devices');
  assert.deepEqual(await evaluate(radios + '.map(d=>d.disabled)'),[false,true,true,true]);
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'no default board');
  await evaluate(`window.importScriptFixture = text => {
    const files = new DataTransfer();
    files.items.add(new File([text],'case.sh'));
    const input=q('#team-author [name=script_file]');
    input.files=files.files;
    input.dispatchEvent(new Event('change',{bubbles:true}));
  }; importScriptFixture('bad script')`);
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('#!/bin/sh')",'invalid local file');
  await evaluate(`fill('#team-author [name=target]','board')`);
  await ready("!!q('.ta-boards input')",'choose a different board target');
  await evaluate(`q('.ta-boards input').click();importScriptFixture(${JSON.stringify(shell.replaceAll('\n','\r\n'))})`);
  await ready("q('#team-author [name=target]').value==='pc' && !!q('.ta-boards input') && !q('#team-author fieldset').disabled",'host script imported');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),shell);
  assert.equal(await evaluate("!!q('.ta-boards input:checked')"),false,'import drops old selection');
  await evaluate("q('#team-author [name=script_file]').dispatchEvent(new Event('cancel',{bubbles:true}))");
  assert.equal(await evaluate("q('#team-author [name=script]')?.value"),shell,'cancelled import keeps the editor and previous script');
  assert.equal(await evaluate('authorFixture.writes.length'),2,'import does not submit');
  await evaluate("q('.ta-boards input').click()");
  await fits();
  await snap('personal-verify');
  await evaluate("authorFixture.expireRead='devices';press('查设备')");
  await ready("!!q('.ta-bottom [href=\"/login\"]') && q('#team-author fieldset').disabled",'show login for expired owner');
  assert.equal(await evaluate("q('.ta-bottom a').target"),'_blank');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),shell);
  assert.equal(await evaluate("!!q('.ta-boards input:checked')"),false);
  await fits();
  await snap('login-required');
  await evaluate("authorFixture.expireRead='';press('已登录，刷新状态')");
  await ready("!!q('.ta-boards input') && !q('#team-author fieldset').disabled",'restore script editor after login');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),shell);
  assert.equal(await evaluate("!!q('.ta-boards input:checked')"),false);
  assert.equal(await evaluate('authorFixture.writes.length'),2,'sign-in never submits a script');
  await evaluate("fill('#team-author [name=target]','board')");
  await ready(radios + '.length===4','change to board script');
  assert.deepEqual(await evaluate(radios + '.map(d=>d.disabled)'),[false,true,false,true]);
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'switching target drops selection');
  await evaluate("q('.ta-boards input').click();fill('.ta-row input[type=search]','0002')");
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'search drops selection');
  await evaluate("press('查设备')");
  await ready(radios + '.length===1','filtered personal board');
  await evaluate("authorFixture.paginate=true;fill('.ta-row input[type=search]','');press('查设备')");
  await ready(radios + '.length===2','first personal page');
  await evaluate("q('.ta-boards input').click();press('下一页')");
  await ready("q('.ta-boards input')?.value==='pc-demo:4'",'second personal page');
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'paging clears the choice');
  await evaluate("authorFixture.legacy=true;press('查设备')");
  await ready("q('.ta-grid [role=alert]')?.textContent.includes('版本')",'older platform does not fall back to room');
  assert.equal(await evaluate("!!q('#team-author [name=device_code]')"),false);
  await evaluate("authorFixture.legacy=authorFixture.paginate=false;authorFixture.delayBoards=true;fill('#team-author [name=target]','pc')");
  await ready('!!authorFixture.releaseBoards','old search pending');
  await evaluate("authorFixture.delayBoards=false;press('机房设备')");
  await ready("!!q('option[value=room-01]')",'room devices');
  await evaluate("authorFixture.releaseBoards()");
  assert.equal(await evaluate("q('option[value=room-01]').disabled"),true);
  assert.equal(await evaluate("q('#team-author [name=device_code]').value"),'','no automatic assignment by default');
  await evaluate("fill('[name=device_code]','room-02')");
  await snap('script');
  await evaluate("press('提交脚本并验证')");
  await ready("!!q('.ta-result') && !q('#team-author fieldset').disabled",'script submitted');
  await evaluate("press('刷新本次验证')");
  await ready("q('.ta-result').textContent.includes('待合入')",'pending merge');
  assert.equal(await evaluate("q('.ta-result').textContent.includes('已合入')"),false);
  assert.equal(await evaluate("q('.ta-result').textContent.includes('平台默认通道 adb')"),true);
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('自动刷新验证与合入进度')"),true);
  await evaluate("authorFixture.merge='merged';authorFixture.scriptSync='different';authorFixture.item.automation_completed=true");
  await ready("q('.ta-result').textContent.includes('已合入') && !q('#team-author fieldset').disabled",'automatic merge check');
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('自动刷新验证与合入进度')"),false);
  assert.equal(await evaluate("q('.ta-result').textContent.includes('送验 aaaaaaaaaaaa · 平台 bbbbbbbbbbbb')"),true);
  assert.equal(await evaluate("q('.ta-bottom .pri').textContent"),'核对脚本版本');
  assert.equal(await evaluate("authorFixture.reads.filter(r=>r.action==='verification').at(-1).request_id"),
    await evaluate('authorFixture.writes[2].request_id'));
  assert.equal(await evaluate("q('#team-author [name=script]').value"),shell);
  await snap('awaiting-script-sync');
  await evaluate("authorFixture.scriptSync='ready';press('核对脚本版本')");
  await ready("q('.ta-result').textContent.includes('已同步本次脚本') && !q('#team-author fieldset').disabled",'same content after sync');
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
  assert.equal('board_sn' in after.writes[2],false);
  assert.equal(after.reads.filter(r => r.action === 'devices').at(-1).source,undefined);
  assert.deepEqual(after.reads.filter(r => r.action === 'verification').map(r => [r.verify_id,r.request_id]),
    Array.from({length:3},()=>[after.uuid,after.writes[2].request_id]));
  assert.equal(await evaluate('JSON.stringify(sessionStorage).includes("##CASE_RESULT##")'),false);
  assert.equal(await evaluate("q('.ta-bottom .pri').textContent"),'查看团队用例');
  await evaluate("press('查看团队用例')");
  await ready("!!q('#board-tests-team-list button')",'updated list');
  await ready("!!q('.team-run-actions select')",'project selection');
  assert.deepEqual(await evaluate("[authorFixture.list.project,q('#board-tests-team-project-filter').value,q('.team-run-actions select').value]"),
    ['dev','dev',''],'the newly created case is visible without selecting its execution project');
  await evaluate(`authorFixture.draft={...authorFixture.item,name:'变更中的版本'};
    q('#board-tests-team-publish').click()`);
  await ready("!!q('.ta-grid main details') && !!q('[name=review_name]')",'new draft over an approved version');
  assert.equal(await evaluate("q('[name=review_name]').value"),'变更中的版本');
  assert.equal(await evaluate("q('.ta-grid main details').textContent.includes('检查终端输出')"),true);
  await evaluate("press('← 返回用例库');delete authorFixture.draft;q('#team-lookup').click()");
  assert.equal(await evaluate("q('#team-author [name=request_id]').value"),after.writes[2].request_id);
  await evaluate("q('#team-author [name=request_id]').focus()");
  for (const type of ['keyDown','keyUp']) await rpc('Input.dispatchKeyEvent',{type,key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
  await ready("q('.ta-result')?.textContent.includes(authorFixture.uuid) && !q('#team-author fieldset').disabled",
    'recovered original verification ID');
  assert.equal(await evaluate("q('#team-author [name=script]').value"),'','receipt must not restore submitted source');
  await evaluate("authorFixture.wrongRun=true");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('验证记录不匹配')",'reject unrelated merge result');
  assert.equal(await evaluate("q('.ta-grid aside').textContent.includes('自动刷新已暂停') && !q('.ta-result').textContent.includes('已合入')"),true);
  await evaluate("authorFixture.wrongRun=false;press('刷新本次验证')");
  await ready("q('.ta-result').textContent.includes('已合入') && !q('#team-author fieldset').disabled",'manual check recovers original verification');
  assert.deepEqual(await evaluate("authorFixture.reads.filter(r=>r.action==='verification').slice(-2).map(r=>r.verify_id)"),
    [after.uuid,after.uuid]);
  await evaluate("press('← 返回用例库')");
  await ready("!!q('.team-run-actions select')",'back to the selected case');
  await evaluate("authorFixture.options.single_project=true;q('#team-new').click();q('#case-start-team').click()");
  await ready("q('#team-author [name=project]')?.required && q('#team-author [name=case_type]')?.required",
    'single project and case type are required');
  await evaluate("fill('#team-author [name=project]','dev')");
  await ready("q('#team-author [name=project]').value==='dev'",'first project selected');
  await evaluate("fill('#team-author [name=project]','test')");
  assert.deepEqual(await evaluate(`[q('#team-author [name=project]').value,!!q('.ta-chosen'),
    q('#team-author').textContent.includes('创建后不可更改'),authorFixture.writes.length]`),
    ['test',false,true,3],'switching the single selection does not submit a definition');
  await evaluate("press('← 返回用例库');delete authorFixture.options.single_project");
  await ready("!!q('#team-new')",'legacy project editor');
  await evaluate("authorFixture.slow=true;q('#team-new').click();q('#case-start-team').click()");
  await ready('!!authorFixture.finish','old options in flight');
  await evaluate(`press('← 返回用例库');authorFixture.slow=false;q('#team-new').click();q('#case-start-team').click()`);
  await ready("!!q('#team-author [name=level]')",'new editor instance');
  await evaluate("authorFixture.finish()");
  assert.equal(await evaluate("q('#team-author [name=level]').textContent.includes('过期分类')"),false);
  for (const [i,title,mode,result] of [[0,'本地 Shell','板端脚本','退出码为 0，串口输出包含「ok」'],
    [1,'深度挂起与 RTC 唤醒','上位机脚本','内容完整'],[2,'离线脚本','板端脚本','退出码为 0'],[3,'本地桌面','AI 按步骤执行','出现终端']]) {
    await evaluate("press('沿用本地步骤')");
    await ready("!!q('#team-author [name=template]')",'local templates');
    await evaluate(`fill('[name=template]','${i}')`);
    assert.equal(await evaluate("q('#team-author [name=script]')?.value || ''"),i===2?'uname -r':'','only full scripts enter the verification draft');
    assert.deepEqual(await evaluate(`[q('#team-author [name=name]').value,q('.ta-modes [aria-pressed=true]').textContent,
      q('.ta-step [name=expected]').value,authorFixture.writes.length]`),[title,mode,result,3]);
  }
  assert.match(await evaluate("q('#team-author [name=prerequisite]').value"),/已登录测试桌面/);
  await evaluate(`press('AI 按步骤执行');fill('#team-author [name=prerequisite]','');
    fill('#team-author [name=name]','检查图形终端');fill('[name=code_prefix]','UI');
    fill('#team-author [name=level]','系统');fill('[name=domain]','基础功能');
    fill('[name=module]','桌面');fill('[name=submodule]','终端');
    fill('.ta-step [name=command]','启动终端');fill('.ta-step [name=expected]','出现命令提示符')`);
  assert.equal(await evaluate("q('#team-author form').checkValidity()"),false,'visual prerequisite is required');
  await evaluate(`fill('#team-author [name=prerequisite]','已登录桌面');
    press('在 TitanX 创建用例')`);
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('请选择适用项目')",'require explicit project');
  assert.equal(await evaluate("authorFixture.writes.length"),3,'no unscoped definition was dispatched');
  await evaluate(`fill('#team-author [name=project]','dev');
    authorFixture.unknown=true;press('在 TitanX 创建用例')`);
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('原提交结果待核对')",'uncertain submission');
  assert.equal(await evaluate("q('#team-author fieldset').disabled"),true);
  await evaluate("authorFixture.unknown=false;press('查询原回执')");
  await ready("q('.ta-bottom')?.textContent.includes('图形用例已生效') && !q('#team-author fieldset').disabled",'effective visual receipt');
  assert.equal(await evaluate("!!q('#team-author [name=review_name]')"),false);
  assert.equal(await evaluate("q('.ta-bottom .pri').textContent"),'查看团队用例');
  assert.equal(await evaluate('authorFixture.writes.length'),4);
  assert.equal(await evaluate('authorFixture.writes[3].execution_mode'),'ai_visual');
  assert.equal(await evaluate('JSON.stringify(authorFixture.writes).includes("private-")'),false);
  assert.equal(await evaluate("!!q('.ta-top .is-tabs')"),false,'visual case has no script tab');
  await evaluate("q('#team-edit').click();fill('#team-author [name=name]','团队终端');press('保存到 TitanX')");
  await ready("!!q('#team-edit') && !q('#team-author fieldset').disabled && q('.ta-grid h3').textContent.includes('团队终端')",
    'restore an accepted update after a lost response');
  const update = await evaluate('authorFixture.writes.at(-1)');
  assert.deepEqual(Object.keys(update).sort(),['action','case_code','name','request_id','revision']);
  assert.equal(update.revision,'c'.repeat(64));
  assert.equal(update.action,'update');
  assert.equal(await evaluate("authorFixture.reads.at(-2).request_id"),update.request_id);
  await evaluate("q('#team-edit').click();fill('#team-author [name=name]','过期名称');authorFixture.revision='b'.repeat(64);press('保存到 TitanX')");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('用例或草稿已变化')",'reject stale edit');
  assert.equal(await evaluate('authorFixture.item.name'),'团队终端');
  await evaluate("press('取消编辑');authorFixture.draft={...authorFixture.item};press('刷新状态')");
  await ready("!q('#team-edit') && !q('#team-author fieldset').disabled",'block update while a draft exists');
  await evaluate(`authorFixture.draft=undefined;authorFixture.item.execution_mode='script';authorFixture.item.review_status=2;press('← 返回用例库')`);
  await ready("!!q('.team-run-actions select')",'plan project');
  assert.equal(await evaluate("q('.team-run-actions').checkValidity()"),false);
  await evaluate("fill('.team-run-actions [name=project]','test')");
  assert.equal(await evaluate("q('.team-run-actions').checkValidity()"),true);
  await evaluate("authorFixture.oneProject=true;q('#board-tests-team-list button').click()");
  await ready("q('.team-run-actions select')?.length===2",'single applicable project');
  assert.equal(await evaluate("q('.team-run-actions select').value"),'test');
  await evaluate("q('#board-tests-team-publish').click()");
  await ready("!!q('.ta-grid') && !q('#team-author fieldset').disabled",'reopen author');
  await evaluate("press('脚本与发布')");
  await ready("!!q('.ta-boards input') && !q('#team-author fieldset').disabled",'board verification');
  const digest = require('node:crypto').createHash('sha256').update(shell).digest('hex');
  await evaluate(`q('.ta-boards input').click();
    authorFixture.main={found:true,case_code:authorFixture.code,target:'pc',engine:'shell',
      content:${JSON.stringify(shell)},content_sha:'${digest}',commit:'d'.repeat(40)};
    press('载入主分支脚本')`);
  await ready("q('#team-author [name=target]').value==='pc' && !!q('.ta-boards input')",'main selected host script');
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'loading another target requires a new choice');
  await evaluate("press('机房设备');fill('[name=device_code]','auto');press('个人板卡')");
  await ready("!!q('.ta-boards input')",'return from automatic scheduling');
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled"),true,'room auto cannot select a personal board');
  await evaluate("q('.ta-boards input').click();authorFixture.accept=false;press('提交脚本并验证')");
  assert.equal(await evaluate('authorFixture.writes.length'),6,'declined verification did not submit');
  assert.match(await evaluate('authorFixture.confirmations.at(-1)'),/上位机 Shell.*DEMO-0002.*pc-demo:2.*不在沙箱内/s);
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await ready("q('.ta-grid aside').textContent.includes('Personal board busy')",'translated board status');
  await evaluate("q('.ta-grid aside').scrollIntoView({block:'start'})");
  await fits();
  await snap('personal-mobile-en');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate("authorFixture.accept=authorFixture.staleBoard=true;press('提交脚本并验证')");
  await ready("q('.ta-bottom [role=alert]')?.textContent.includes('板卡已更换') && !!q('.ta-boards input')",
    'refresh stale board list without resubmitting');
  assert.equal(await evaluate("q('.ta-bottom .pri').disabled && authorFixture.writes.length===7"),true,
    'rejected personal selection needs a new explicit choice');
  await evaluate("authorFixture.staleBoard=false;q('.ta-boards input').click();press('提交脚本并验证')");
  await ready("!!q('.ta-result') && !q('#team-author fieldset').disabled",'personal verification submitted');
  const sent = await evaluate('authorFixture.writes.at(-1)');
  assert.deepEqual([sent.action,sent.target,sent.device_code,sent.board_sn,sent.script],
    ['submit_script','pc','pc-demo:2','DEMO-0002',shell]);
  await evaluate("press('← 返回用例库')");
  await ready("!!q('.team-run-actions select')",'published board plan');
  await selfReviews({evaluate,ready,rpc,snap,fits});
  await evaluate("authorFixture.accept=false;q('.team-run-actions').requestSubmit()");
  assert.equal(await evaluate('authorFixture.starts.length'),0,'cancel board plan');
  const selectCase = "q('#board-tests-team-list button').click()";
  await evaluate(`authorFixture.host={target:'pc',pc_shell_access:'owner_required',script_sha256:'${digest}',device_code:'pc-demo:2'};${selectCase}`);
  await ready("q('.team-execution')?.textContent.includes('主用户')",'owner required');
  await evaluate("authorFixture.host.pc_shell_access='unavailable';" + selectCase);
  await ready("q('.team-execution')?.textContent.includes('等工位上报后再刷新')",'worker status hint');
  assert.equal(await evaluate("!!q('#team-view-host-script')"),false,'unconfirmed workstation cannot preview and run');
  await evaluate("authorFixture.host.pc_shell_access='allowed';authorFixture.host.script_sha256='invalid';" + selectCase);
  await ready("q('.team-execution')?.textContent.includes('无法核对')",'invalid digest blocked');
  await evaluate("authorFixture.host.script_sha256=authorFixture.main.content_sha;" + selectCase);
  await ready("!!q('#team-view-host-script')",'older services can still confirm a reviewed host script');
  for (const [status,effective,runnable,badge,message] of [
    [0,undefined,true,'待评审','无法确认此用例已生效'],
    [2,false,true,'未生效','尚未生效'],
    [2,'true',true,'生效状态未知','无法确认此用例已生效'],
    [2,null,true,'生效状态未知','无法确认此用例已生效'],
    [0,true,false,'已生效','无法核对'],
  ]) {
    await evaluate(`Object.assign(authorFixture.host,{review_status:${status},reviewed:${status===2},
      effective:${JSON.stringify(effective)},runnable:${runnable}});` + selectCase);
    await ready(`q('.team-execution')?.textContent.includes('${message}')`,'blocked host definition, status ' + status);
    assert.equal(await evaluate("q('#board-tests-team-detail .case-title span').textContent"),badge);
    if (typeof effective === 'boolean')
      assert.equal(await evaluate("q('#board-tests-team-list button[aria-current] small span:last-child').textContent"),badge);
    assert.equal(await evaluate("!!q('#team-view-host-script, #case-team-add-step, .team-run-actions')"),false);
    if (effective === false) await snap('inactive-host');
  }
  await evaluate("Object.assign(authorFixture.host,{review_status:0,reviewed:false,effective:true,runnable:true});" + selectCase);
  await ready("!!q('#team-view-host-script') && !!q('#case-team-add-step')",'active host version during a pending review');
  assert.equal(await evaluate("q('#board-tests-team-detail .case-title span').textContent"),'已生效');
  assert.ok(await evaluate("q('#board-tests-team-detail').textContent.includes('草稿不参与执行')"));
  assert.equal(await evaluate("q('.team-run-actions .pri').disabled"),true,'preview required before execution');
  await evaluate("authorFixture.delayScript=true;q('#team-view-host-script').click()");
  await ready('!!authorFixture.releaseScript','preview in flight');
  await evaluate("authorFixture.delayScript=false;" + selectCase);
  await ready("!!q('#team-view-host-script') && !q('#team-view-host-script').disabled",'another detail');
  await evaluate("authorFixture.releaseScript()");
  assert.equal(await evaluate("!!q('.team-host-script pre')"),false,'stale preview ignored');
  await evaluate("authorFixture.main.content_sha='0'.repeat(64);q('#team-view-host-script').click()");
  await ready("q('.team-host-script [role=alert]')?.textContent.includes('版本不符')",'digest mismatch');
  await evaluate("q('.team-run-actions').requestSubmit()");
  assert.equal(await evaluate('authorFixture.starts.length'),0,'mismatched script cannot run');
  await evaluate("authorFixture.main.content_sha=authorFixture.host.script_sha256;q('#team-view-host-script').click()");
  await ready("!!q('.team-host-script pre') && !q('.team-run-actions .pri').disabled",'checked host preview');
  assert.equal(await evaluate("q('.team-host-script pre').textContent"),shell);
  await snap('personal-host');
  await evaluate("q('#case-team-add-step').click()");
  await ready("q('#case-plan-editor')?.checkVisibility()",'active case added to a plan');
  await evaluate("[...q('#case-plan-editor').querySelectorAll('button')].find(b=>b.textContent==='计划 JSON').click()");
  assert.deepEqual(await evaluate("JSON.parse(q('#case-plan-editor textarea').value).steps"),[
    {kind:'titanx',case_id:'81',case_code:'OS_UI_0012',project:'test',rounds:1,script_sha256:digest},
  ],'the plan pins the active script without sending a draft or claiming approval');
  await evaluate("q('#board-tests-catalogue-tab').click()");
  await ready("q('#team-view-host-script')===null && q('.team-host-script pre')?.checkVisibility()",'return to checked script');
  await evaluate("q('.team-run-actions').requestSubmit()");
  const confirmation = await evaluate('authorFixture.confirmations.at(-1)');
  for (const value of [digest,boardKey,serial,'pc-demo:2','OS_UI_0012','验证板']) assert.ok(confirmation.includes(value),value);
  assert.equal(await evaluate('authorFixture.starts.length'),0,'cancel host plan');
  await evaluate('authorFixture.accept=true');
  await evaluate("q('.team-run-actions').requestSubmit()");
  await ready('authorFixture.starts.length===1','run via TitanX');
  const plan = await evaluate('authorFixture.starts[0]');
  assert.deepEqual([plan.serial,plan.project,plan.case,plan.script_sha256,plan.source],[serial,'test',81,digest,'titanx']);
  assert.equal('script' in plan || 'visual_sha256' in plan || 'effective' in plan || 'review_status' in plan,false);
  await stationRuns({evaluate,ready,rpc,snap,digest});
  return {titanx_author:true, lost_response_recovered:true, review:true, self_review:true, verify_merge:true, project:true,
    workstation_catalogue:true, batch_preflight:true, batch_receipts:true, serial_ports:true, local_boards:true, no_boards:true,
    personal_verification:true, host_version_confirmation:true, stale_board_search:true, stale_host_preview:true,
    visual_author:true, uncertain_result:true, stale_editor_guard:true, draft_review:true, local_templates:true};
};
