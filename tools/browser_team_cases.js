'use strict';
const assert = require('node:assert/strict');

module.exports = async function teamCases({evaluate, rpc, until, boardKey, serial, connection, scoped = false, saveScreenshot}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    const scoped = ${scoped};
    const scope = ${JSON.stringify({key:boardKey, serial, connection_id:connection})};
    const catalogue = Array.from({length:22}, (_, i) => ({id:i+1, name:'接口检查 ' + String(i+1).padStart(2,'0'),
      code:'CASE-' + (i+1), personal:true, automated:true, review_status:2, runnable:true,
      execution_mode:'script', target:'board', script_sha256:'a'.repeat(64),
      prerequisite:'已准备测试设备', steps:[{command:'echo ready',expected:'ready'}]}));
    const fixture = window.teamFixture = {queries:[], starts:[], confirmations:[], denied:[], access:false, localRuns:[]};
    const previous = '9'.repeat(32);
    if (!scoped) sessionStorage.setItem('decklab-visual-run:' + scope.serial, previous);
    const visual = {...catalogue[0], name:'画板绘制直线', required_system:'debian',required_desktop:'gnome', script_sha256:undefined, execution_mode:'ai_visual',
      review_status:2, reviewed:true, target:'desktop', desktop_access:'allowed', visual_sha256:'b'.repeat(64),
      steps:[{command:'打开画板',expected:'画板已打开'},{command:'选择画笔',expected:'画笔可用'},
        {command:'画一条线',expected:'出现直线'}]};
    const pinyin = {...visual, id:4931, code:'OS_DEBIAN_FCITX_0001', name:'拼音专项', projects_explicit:true,
      project:'K3', projects:[{code:'K3'}], visual_sha256:'500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a',
      steps:Array.from({length:10},()=>({command:'模拟操作',expected:'检查输入'}))};
    const pinyinDefinition = () => fixture.noCode ? {...pinyin,code:undefined} : pinyin;
    const login = {id:'SIGN-IN',session:'login',title:'登录桌面',login_action:'sign-in'};
    let local;
    const task = {id:'team-fixture', kind:'team-plan', state:'completed', progress:{total:2},
      result:{source:'titanx', personal:true, case_name:catalogue[21].name, completed_rounds:2, platform_device:'test-board',
        platform_task_id:19, recent_rounds:[{round:2,status:'passed'}]}};
    window.confirm = text => { fixture.confirmations.push(text); return true; };
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      function deny() {
        fixture.denied.push(url.pathname + url.search);
        return Promise.resolve(Response.json({error:'requires station owner'}, {status:403}));
      }
      if (scoped && url.pathname === '/api/access') return fetch(input, options).then(async response => {
        fixture.access = true;
        return Response.json({...await response.json(), maintenance_browser_session:true, board_recovery_authorized:false, case_library_admin:true,
          grant_actor:'fleet-maintainer-fixture', grant_role:'maintainer', grant_scope:'device'});
      });
      if (url.pathname === '/api/hardware' && url.searchParams.has('test_cases'))
        return scoped ? deny() : Promise.resolve(Response.json({test_cases:['rtc-wake']}));
      if (url.pathname === '/api/board-test-cases') {
        if (scoped && Object.entries(scope).some(([key, value]) => url.searchParams.get(key) !== value)) return deny();
        return Promise.resolve(Response.json({test_cases:['rtc-wake'], cases:[{id:'rtc-wake', kind:'builtin', name:'内置休眠'}]}));
      }
      if (url.pathname === '/api/tasks' && url.searchParams.get('limit') === '100')
        return Promise.resolve(Response.json({tasks:[]}));
      if (url.pathname === '/api/team-test-cases') {
        const params = Object.fromEntries(url.searchParams);
        fixture.queries.push(params);
        if (scoped && params.view === 'authoring' && params.action === 'script')
          return Promise.resolve(Response.json({found:true,case_code:params.case_code,engine:'shell',target:'pc',
            content:'echo sample',content_sha:'a'.repeat(64)}));
        if (['groups','members','retry'].includes(params.view)) return deny();
        if (scoped && (!['cases','detail','round','plans','personal-logs'].includes(params.view)
            || Object.entries(scope).some(([key,value]) => params[key] !== value))) return deny();
        if (params.view === 'plans') return Promise.resolve(Response.json({
          configured:true, personal:true, mapped:true, plans:[], has_more:false}));
        if (params.view === 'personal-logs') {
          if (Object.entries(scope).some(([key,value]) => params[key] !== value)) return deny();
          if (fixture.logFailure) return Promise.resolve(Response.json({error:fixture.logFailure}, {status:502}));
          if (params.plan_id === '74') return Promise.resolve(Response.json({configured:false}));
          const history = {plan_id:params.plan_id, job_id:'job_7', running:!params.cursor, state:'进行中',
            cases:[{id:'9007199254740993',code:'CASE-1',state:'运行中',name:'接口检查',times:2}],
            logs:[params.cursor ? 'older line' : params.task_case_id ? 'selected round ' + params.round : 'setup log'],
            cursor:params.cursor ? undefined : '9007199254740995'};
          if (params.plan_id === '71') return new Promise(resolve => {
            fixture.pendingLog = () => resolve(Response.json({...history, logs:['stale log']}));
          });
          if (params.plan_id === '73') return Promise.resolve(Response.json({...history, plan_id:'72'}));
          return Promise.resolve(Response.json(history));
        }
        if (params.view === 'detail') {
          if (fixture.pinyin && params.id === '4931') return Promise.resolve(Response.json({
            mapped:true, case:pinyinDefinition()}));
          if ((fixture.visual || scoped) && params.id === '1')
            return Promise.resolve(Response.json({mapped:true, case:{...visual,...fixture.override}}));
          const data = {mapped:true,case:catalogue[Number(params.id)-1]};
          if (fixture.legacyDetail) data.case = {...data.case,personal:false};
          if (params.id === '21') return new Promise(resolve => {
            fixture.finishPreviousDetail = () => resolve(Response.json(data));
          });
          return Promise.resolve(Response.json(data));
        }
        if (params.view === 'round') return Promise.resolve(Response.json({round:{},commands:[],logs:[]}));
        if (fixture.catalogueFailure) return Promise.resolve(Response.json({error:'用例列表读取失败'}, {status:502}));
        const items = fixture.pinyin ? [pinyinDefinition()] : fixture.visual ? [visual, catalogue[1]] :
          params.name === '22' ? [catalogue[21]] : params.name === '第二次' ? catalogue.slice(0,4) : catalogue;
        const size = scoped || params.name === '第二次' ? 2 : 20;
        const page = Number(params.page);
        const result = {configured:true,personal:!fixture.legacyList,page,page_size:size,total:items.length,
          cases:items.slice((page-1)*size,page*size)};
        if (params.name === '第一次') return new Promise(resolve => {
          fixture.finishPreviousSearch = () => resolve(Response.json({...result,cases:[catalogue[7]]}));
        });
        return Promise.resolve(Response.json(result));
      }
      if (url.pathname === '/api/visual-case-catalog') return Promise.resolve(Response.json({
        can_edit:true, desktop_usb_supported:true, pinyin_input_supported:fixture.input, revision:'fixture-catalogue', cases:[login,{session:'desktop',id:'DESKTOP',title:'内置桌面用例'}]}));
      if (url.pathname === '/api/visual-login-account') {
        fixture.accountQuery = Object.fromEntries(url.searchParams);
        return Promise.resolve(Response.json({password_saved:true, can_edit:true, revision:'c'.repeat(64)}));
      }
      if (url.pathname === '/api/visual-case-run') {
        if (url.searchParams.get('run_id') === previous) {
          fixture.restored = true;
          return Promise.resolve(Response.json({run_id:previous, board:scope, stage:'desktop', state:'completed',
            cases:[{id:'OTHER', title:'之前的桌面用例'}], results:[{id:'OTHER', verdict:'PASS', turn_id:'old'}]}));
        }
        if (options?.method === 'POST') {
          const body = JSON.parse(options.body);
          fixture.localRuns.push(body);
          if (fixture.stale) return Promise.resolve(Response.json({error:'团队用例版本已变化'}, {status:409}));
          const signIn = body.stage === 'team-login-desktop';
          const steps = visual.steps.map(({command, expected},i) => ({id:'TX-1-'+(i+1),title:command,
            session:'desktop',steps:command, assertion:expected}));
          local = {...body, board:scope, state:'running', team_case:visual, results:[], cases:signIn ? [login,...steps] : steps};
          if (fixture.loseReply) return Promise.reject(new Error('模拟回执丢失'));
        }
        if (!local || (url.searchParams.has('run_id') && url.searchParams.get('run_id') !== local.run_id)) return deny();
        if (fixture.finished) {
          const signIn = local.stage === 'team-login-desktop';
          local.state = 'completed';
          if (local.desktop_transport==='usb') local.desktop_connection={provider:'rdp',transport:'usb',boot_id:'00000000-0000-0000-0000-000000000000'};
          local.results = signIn ? [{id:login.id,verdict:'PASS'}, {id:'TX-1-1', verdict:'FAIL', answer:'没有打开'}] :
            local.cases.map(row => ({id:row.id, verdict:'PASS'}));
          local.team_verdict = signIn ? 'FAIL' : 'PASS';
          local.team_stopped_at = signIn ? 'TX-1-1' : undefined;
        }
        if (url.searchParams.has('serial')) return Promise.resolve(Response.json({runs:[{...local, team_case:undefined,
          created:1, title:visual.name, team_completed:local.state === 'running' ? 0 : 1, team_total:3,
          completed:local.results.length, total:4, verdicts:{}}]}));
        return Promise.resolve(Response.json(local));
      }
      if (url.pathname === '/api/task-start') {
        fixture.starts.push(JSON.parse(options.body));
        return Promise.resolve(Response.json({task}));
      }
      if (url.pathname === '/api/task' && url.searchParams.get('id') === task.id)
        return Promise.resolve(Response.json({task}));
      return fetch(input, options);
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  if (scoped) await until(() => evaluate('teamFixture.access'), 'maintenance session metadata');
  await evaluate(`window.teamNode = name => document.getElementById('board-tests-team-' + name);
    window.teamSearch = name => {
      teamNode('name').value = name;
      teamNode('name').dispatchEvent(new InputEvent('input',{bubbles:true}));
      teamNode('search').requestSubmit();
    };
    document.querySelector(${JSON.stringify(board)}).click(); document.getElementById('b-board-tests').click();`);
  await until(() => evaluate(`Boolean(teamNode('tab'))`), 'case library');
  if (scoped) {
    await until(() => evaluate(`teamNode('tab').getAttribute('aria-pressed') === 'true' &&
      teamNode('list').querySelectorAll('button').length === 2`), 'board-scoped team catalogue opens directly');
    assert.deepEqual(await evaluate(`[teamNode('group') === null, document.getElementById('titanx-setup-open').hidden,
      document.getElementById('board-tests-new-case') === null, document.getElementById('board-tests-local-tab').textContent]`),
    [true,true,false,'本地调试']);
    assert.ok(await evaluate("!!document.getElementById('team-new') && !!document.getElementById('team-lookup')"),
      'maintainers can author shared definitions');
    assert.equal(await evaluate(`!!document.querySelector('#b-station-cases,#team-open-station')`),false,
      'a board grant cannot launch station-wide tests');
    await evaluate(`teamFixture.override={execution_mode:'script',target:'pc',pc_shell_access:'allowed',
      script_sha256:'a'.repeat(64),device_code:'pc-demo:2'}; teamNode('list').querySelector('button').click()`);
    await until(() => evaluate("document.getElementById('team-view-host-script')?.checkVisibility()"), 'preview host script');
    await evaluate("document.getElementById('team-view-host-script').click()");
    await until(() => evaluate("teamNode('detail').textContent.includes('echo sample')"), 'verify host script');
    assert.deepEqual(await evaluate(`(() => {
      const input = teamNode('detail').querySelector('input[name="rounds"]');
      const valid = [500,1000,1001].map(n => {input.value = String(n); return input.checkValidity();});
      input.value = '1';
      return valid;
    })()`), [true,true,false], 'the reviewed personal host script supports long plans');
    assert.equal(await evaluate("teamFixture.starts.length"), 0, 'preview has no side effects');
    await evaluate('delete teamFixture.override');
    await evaluate(`teamNode('list').querySelector('button').click()`);
    await until(() => evaluate(`teamNode('detail').querySelector('form')?.checkVisibility()`), 'scoped launch form');
    await until(() => evaluate("teamNode('local-visual')?.checkVisibility()"), 'choose either engine on the granted board');
    assert.ok(await evaluate("document.getElementById('board-tests-team-publish')?.checkVisibility()"));
    if (saveScreenshot) await saveScreenshot('team-maintainer-engines.png');
    await evaluate(`const form = teamNode('detail').querySelector('form');
      form.elements.namedItem('rounds').value = '2'; form.requestSubmit();`);
    await until(() => evaluate(`document.getElementById('board-tests-show-runs').getAttribute('aria-pressed') === 'true' &&
      document.getElementById('board-tests-result').textContent.includes('计划 #19')`), 'scoped task receipt in run history');
    const {queries, starts, denied} = await evaluate('teamFixture');
    assert.deepEqual(denied, []);
    assert.deepEqual(queries.filter(item => ['cases','detail'].includes(item.view)).map(({view, key, serial, connection_id}) =>
      [view,key,serial,connection_id]), [['cases',boardKey,serial,connection],['detail',boardKey,serial,connection],
        ['detail',boardKey,serial,connection]]);
    assert.equal(starts.length,1);
    const {key, serial: submittedSerial, connection_id, source, kind, rounds} = starts[0];
    assert.deepEqual([key,submittedSerial,connection_id,source,kind,rounds],
      [boardKey,serial,connection,'titanx','board-test',2]);
    return {maintenance_catalogue:true, station_settings_hidden:true, exact_team_scope:true, scoped_task_receipt:true};
  }
  await evaluate(`teamNode('tab').click();`);
  await until(() => evaluate(`!teamNode('group') &&
    teamNode('status').textContent.includes('1 / 2')`), 'initial team catalogue');
  await evaluate(`teamFixture.legacyList = true; teamSearch('旧目录');`);
  await until(() => evaluate(`teamNode('status').textContent.includes('更新工位服务') &&
    !teamNode('list').querySelector('button') && !document.getElementById('team-new')`), 'unsupported catalogue is not actionable');
  await evaluate(`teamFixture.legacyList = false; teamSearch('');`);
  await until(() => evaluate(`teamNode('list').querySelectorAll('button').length === 20`), 'personal catalogue restored');
  await evaluate(`teamFixture.legacyDetail = true; teamNode('list').querySelector('button').click();`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('更新工位服务') &&
    !teamNode('detail').querySelector('form') && !teamFixture.starts.length`), 'unsupported details cannot launch a plan');
  await evaluate('delete teamFixture.legacyDetail');
  await evaluate(`window.originalSearch = teamNode('name'); teamNode('name').focus();
    teamSearch('第一次'); teamSearch('第二次');`);
  await until(() => evaluate(`teamNode('list').textContent.includes('接口检查 01') &&
    !teamNode('next').disabled`), 'new search results');
  await evaluate(`teamFixture.finishPreviousSearch()`);
  assert.deepEqual(await evaluate(`[originalSearch === teamNode('name'), document.activeElement === originalSearch,
    teamNode('name').value, teamNode('list').textContent.includes('接口检查 08')]`), [true,true,'第二次',false]);
  await evaluate(`teamNode('next').click()`);
  await until(() => evaluate(`teamNode('status').textContent.includes('2 / 2')`), 'server page two');
  assert.ok(await evaluate(`teamFixture.queries.some(q => q.name === '第二次' && q.page === '2')`));

  await evaluate(`teamSearch('个人');`);
  const logs = "document.querySelector('#case-record-logs .tx-personal-logs')";
  await until(() => evaluate("!teamNode('group')"), 'personal catalogue');
  await evaluate("document.getElementById('board-tests-show-runs').click()");
  await until(() => evaluate(`Boolean(${logs}) && !teamNode('group')`), 'personal station log lookup');
  await evaluate(`window.logsPanel = ${logs};
    logsPanel.open = true;
    window.logRequest = id => {
      const field = logsPanel.querySelector('input[name=plan]');
      field.value = id;
      field.dispatchEvent(new InputEvent('input',{bubbles:true}));
      field.form.requestSubmit();
    };
    logRequest('71'); logRequest('72');`);
  await until(() => evaluate(`logsPanel.textContent.includes('setup log')`), 'personal job log');
  await evaluate(`teamFixture.pendingLog();
    const picker = logsPanel.querySelector('select');
    picker.value = '9007199254740993'; picker.dispatchEvent(new Event('change',{bubbles:true}));`);
  await until(() => evaluate(`logsPanel.textContent.includes('selected round 1')`), 'personal case log');
  await evaluate(`const round = logsPanel.querySelector('input[name=round]');
    round.value = '2'; round.dispatchEvent(new InputEvent('input',{bubbles:true}));
    round.form.requestSubmit();`);
  await until(() => evaluate(`logsPanel.textContent.includes('selected round 2')`), 'personal next round');
  if (saveScreenshot) {
    await evaluate(`logsPanel.scrollIntoView({block:'nearest'})`);
    await saveScreenshot('titanx-personal-round.png');
  }
  await evaluate(`teamFixture.logFailure = '上一页暂时不可用';
    logsPanel.querySelector('section > button:last-child').click()`);
  await until(() => evaluate(`logsPanel.textContent.includes('上一页暂时不可用') &&
    logsPanel.textContent.includes('selected round 2') && !!logsPanel.querySelector('section > button:last-child')`),
    'failed pagination preserves the page and cursor');
  await evaluate(`teamFixture.logFailure = ''; logsPanel.querySelector('section > button:last-child').click()`);
  await until(() => evaluate(`logsPanel.textContent.includes('older line')`), 'personal earlier log page');
  assert.ok(await evaluate(`teamFixture.queries.some(q => q.view === 'personal-logs' && q.plan_id === '72' &&
    q.task_case_id === '9007199254740993' && q.round === '2' && q.cursor === '9007199254740995') &&
    !logsPanel.textContent.includes('stale log')`));
  await evaluate(`teamFixture.logFailure = '所选轮次不可用';
    const field = logsPanel.querySelector('input[name=round]');
    field.value = '1'; field.dispatchEvent(new InputEvent('input',{bubbles:true})); field.form.requestSubmit();`);
  await until(() => evaluate(`logsPanel.textContent.includes('所选轮次不可用') &&
    logsPanel.querySelector('select')?.value === '9007199254740993' && !logsPanel.textContent.includes('older line')`),
    'failed scope change hides unrelated lines but keeps the selector');
  await evaluate(`teamFixture.logFailure = '';
    const scope = logsPanel.querySelector('select'); scope.value = ''; scope.dispatchEvent(new Event('change',{bubbles:true}));`);
  await until(() => evaluate(`logsPanel.textContent.includes('setup log') && !logsPanel.querySelector('input[name=round]')`),
    'job scope remains available after a case log failure');
  await evaluate(`logRequest('73')`);
  await until(() => evaluate(`logsPanel.textContent.includes('返回的日志与所选计划不符') && !logsPanel.textContent.includes('setup log')`),
    'mismatched reply ends loading without displaying another plan');
  await evaluate(`logRequest('74')`);
  await until(() => evaluate(`logsPanel.textContent.includes('查看本次日志需要原 TitanX 个人接入') && !logsPanel.querySelector('select')`),
    'disconnected personal profile ends loading');
  await evaluate(`document.getElementById('board-tests-catalogue-tab').click(); teamSearch('');`);
  await until(() => evaluate(`!${logs} && !teamNode('group') &&
    teamNode('status').textContent.includes('22 项用例')`), 'return to catalogue');
  assert.equal(await evaluate(`teamNode('list').querySelectorAll('button').length`), 20);
  await evaluate(`teamSearch('22');`);
  await until(() => evaluate(`teamNode('list').querySelectorAll('button').length === 1 &&
    teamNode('list').textContent.includes('接口检查 22')`), 'catalogue name filter');
  await evaluate(`teamSearch('');`);
  await until(() => evaluate(`teamNode('list').querySelectorAll('button').length === 20`), 'catalogue filter cleared');
  await evaluate(`teamNode('next').click()`);
  await until(() => evaluate(`teamNode('status').textContent.includes('2 / 2') &&
    teamNode('list').querySelectorAll('button').length === 2`), 'catalogue page two');
  await evaluate(`const buttons = teamNode('list').querySelectorAll('button');
    buttons[0].click(); buttons[1].click();`);
  await until(() => evaluate(`teamNode('detail').querySelector('h3')?.textContent === '接口检查 22'`), 'latest team detail');
  await evaluate(`teamFixture.finishPreviousDetail()`);
  assert.ok(await evaluate(`teamNode('list').querySelector('[aria-current]').textContent.includes('CASE-22') &&
    teamNode('detail').textContent.includes('评审') && teamNode('detail').textContent.includes('echo ready') &&
    teamNode('detail').querySelector('h3').textContent === '接口检查 22'`));
  assert.deepEqual(await evaluate(`(() => {
    const {id, key, serial, connection_id} = teamFixture.queries.find(q => q.view === 'detail' && q.id === '22');
    return [id, key, serial, connection_id];
  })()`), ['22',boardKey,serial,connection]);

  await evaluate(`const form = teamNode('detail').querySelector('form');
    form.elements.namedItem('rounds').value = '2'; form.requestSubmit(); form.requestSubmit();`);
  await until(() => evaluate(`document.getElementById('board-tests-result').textContent.includes('计划 #19')`), 'durable team task receipt');
  const starts = await evaluate(`teamFixture.starts.map(({key,serial,connection_id,kind,source,case:caseId,case_code,rounds,request_id}) =>
    ({key,serial,connection_id,kind,source,caseId,case_code,rounds,request_id}))`);
  assert.equal(starts.length,1);
  const {request_id, ...payload} = starts[0];
  assert.ok(request_id);
  assert.deepEqual(payload,{key:boardKey,serial,connection_id:connection,kind:'board-test',source:'titanx',caseId:22,case_code:'CASE-22',rounds:2});
  assert.equal(await evaluate(`sessionStorage.getItem(${JSON.stringify('decklab-board-test:'+serial)})`), null);
  await evaluate(`teamNode('tab').click();`);
  await until(() => evaluate(`teamNode('list').textContent.includes('接口检查 22')`), 'team page restored');
  await evaluate(`teamNode('list').querySelectorAll('button')[1].click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('button[type="submit"]')?.disabled === false`),
    'acknowledged previous submission allows another run');

  await evaluate(`document.getElementById('board-tests-close').click();
    history.replaceState(null, '', ${JSON.stringify('#device='+serial+'&plan=123&job=job_1&record=321')});`);
  await until(() => evaluate(`!document.getElementById('board-tests-dialog').open &&
    location.hash.includes('record=321')`), 'retry link selected');
  await evaluate(`document.getElementById('b-board-tests').click();`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('旧复测链接已停用')`), 'legacy link is read-only');
  assert.ok(await evaluate(`!teamNode('detail').querySelector('form') && teamFixture.starts.length === 1 &&
    !teamFixture.starts[0].retry && !teamFixture.queries.some(q => ['groups','members','retry'].includes(q.view))`));
  await evaluate(`document.getElementById('board-tests-close').click();
    history.replaceState(null, '', ${JSON.stringify('#device='+serial)});
    teamFixture.catalogueFailure = true;`);
  await until(() => evaluate(`!document.getElementById('board-tests-dialog').open`), 'retry view closed');
  await evaluate(`document.getElementById('b-board-tests').click(); teamNode('tab').click();`);
  await until(() => evaluate("teamNode('status').textContent.includes('用例列表读取失败')"), 'catalogue unavailable');
  await evaluate("document.getElementById('board-tests-show-runs').click()");
  await until(() => evaluate(`teamNode('status').textContent.includes('用例列表读取失败') && Boolean(${logs})`),
    'local personal profile enables log lookup even if the catalogue fails');
  await evaluate(`window.logsPanel = ${logs}; logsPanel.open = true; logRequest('72');`);
  await until(() => evaluate(`logsPanel.textContent.includes('setup log') && teamNode('status').textContent.includes('用例列表读取失败')`),
    'manual log lookup independent of catalogue failure');
  await evaluate(`document.getElementById('board-tests-catalogue-tab').click();teamFixture.catalogueFailure = false; teamSearch('');`);
  await until(() => evaluate(`Boolean(teamNode('list').querySelector('button')) && !teamNode('group')`), 'personal catalogue');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('form')?.checkVisibility()`), 'personal launch');
  await evaluate(`teamNode('detail').querySelector('form').requestSubmit()`);
  await until(() => evaluate(`document.getElementById('board-tests-plan-log')?.checkVisibility()`), 'receipt plan link in local run history');
  await evaluate(`teamFixture.catalogueFailure = true; document.getElementById('board-tests-plan-log').click()`);
  await until(() => evaluate(`document.querySelector('.tx-personal-logs[open]')?.textContent.includes('setup log') &&
    document.getElementById('board-tests-show-runs').getAttribute('aria-pressed')==='true' &&
    teamFixture.queries.filter(q => q.view === 'personal-logs' && q.task_id === 'team-fixture' && q.plan_id === '19').length === 1`),
    'receipt link opens the original personal plan logs');
  await evaluate(`document.getElementById('board-tests-catalogue-tab').click();teamFixture.catalogueFailure=false; teamFixture.visual=true; teamSearch('');
    window.localNode = id => document.getElementById('board-tests-visual-' + id);`);
  await until(() => evaluate(`Boolean(teamNode('list').querySelector('button'))`), 'personal visual catalogue');
  await evaluate(`teamFixture.override={review_status:1};teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('尚未通过评审')`), 'unreviewed steps');
  assert.equal(await evaluate(`!!teamNode('local-visual')`), false);
  await evaluate(`teamFixture.override={projects_explicit:false,projects:[{code:'K3',name:'K3'}]};
    teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('尚未指定适用项目') &&
    !teamNode('local-visual') && !teamNode('detail').querySelector('.team-run-actions')`),'inherited projects do not authorize a Debian case');
  await evaluate(`teamFixture.override={projects_explicit:true,project:'Debian-K3',projects:[{code:'Debian-K3',name:'Debian-K3'}]};
    teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('local-visual')?.checkVisibility()`), 'local run option');
  assert.equal(await evaluate(`teamNode('detail').querySelector('input[name="rounds"]').max`), '100', 'visual limit');
  assert.equal(await evaluate(`teamNode('local-visual').disabled`), false, 'DeckLab is offered next to TitanX');
  assert.ok(await evaluate(`!document.querySelector('.tx-personal-logs[open]') &&
    teamNode('list').querySelector('[aria-current=true]').textContent.includes('画板绘制直线') &&
    teamNode('detail').textContent.includes('仅限 Debian GNOME') &&
    teamNode('detail').querySelectorAll('.case-steps li').length === 3`), 'the selected case shows all steps above the fold without old logs');
  if (saveScreenshot) await saveScreenshot('team-visual-definition.png');
  const previousStarts = await evaluate('teamFixture.starts.length');
  await evaluate(`const body = teamNode('local-visual').closest('.board-tests-body');
    body.style.maxHeight='240px'; body.scrollTop=body.scrollHeight; teamNode('local-visual').click()`);
  await until(() => evaluate(`localNode('login-first') && !localNode('run').disabled`), 'local team selection');
  assert.ok(await evaluate(`teamFixture.restored && !localNode('results').textContent && !localNode('status').textContent &&
    localNode('archive').hidden && localNode('run').closest('.board-tests-body').scrollTop === 0`),
    'the selected definition cannot inherit the previous desktop result or scroll position');
  await evaluate(`localNode('run').closest('.board-tests-body').style.maxHeight=''`);
  assert.ok(await evaluate(`localNode('stage').value === 'team' && localNode('case').value === 'TX-1' &&
    localNode('definition').textContent.includes('出现直线') && localNode('edit').hidden &&
    !teamFixture.localRuns.length && teamFixture.starts.length === ${previousStarts}`));
  if (saveScreenshot) await saveScreenshot('team-visual-selection.png');
  assert.equal(await evaluate(`!!localNode('usb')`),false);
  await evaluate(`teamFixture.loseReply=true;localNode('login-first').click()`);
  await until(() => evaluate(`!localNode('run').disabled && localNode('login-first').checked`), 'ready for local login');
  assert.ok(await evaluate(`localNode('usb') && !localNode('usb').checked`));
  await evaluate(`localNode('usb').click()`);
  if (saveScreenshot) await saveScreenshot('team-visual-usb.png');
  assert.deepEqual(await evaluate('teamFixture.accountQuery'), {key:boardKey,serial,connection_id:connection});
  await evaluate(`localNode('run').click();localNode('run').click()`);
  await until(() => evaluate(`localNode('run').disabled && localNode('status').textContent.includes('步骤 0 / 3')`),
    'recover the same local request after a lost response');
  assert.ok(await evaluate(`localNode('status').textContent.includes('未确认桌面连接')`));
  await evaluate(`teamNode('tab').click()`);
  await until(() => evaluate(`Boolean(teamNode('list').querySelector('button'))`), 'personal list while running locally');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('查看本地运行')`), 'avoid a competing platform submission');
  assert.equal(await evaluate(`!!teamNode('detail').querySelector('form')`),false);
  await evaluate(`teamNode('detail').querySelector('.team-execution button').click()`);
  const [{run_id: localId,client_id: localClient,source:localSource,...localRequest}] = await evaluate('teamFixture.localRuns');
  assert.match(localId, /^[a-f0-9]{32}$/);
  assert.deepEqual(localRequest, {key:boardKey,serial,connection_id:connection, stage:'team-login-desktop',desktop_transport:'usb',case_id:'TX-1',case_code:'CASE-1',
    visual_sha256:'b'.repeat(64),login_account_revision:'c'.repeat(64),revision:'fixture-catalogue',camera_test_card:false});
  await evaluate(`localNode('history').click()`);
  await until(() => evaluate(`localNode('history-list').textContent.includes('步骤 0 / 3')`), 'history while running');
  await evaluate(`teamFixture.finished=true`);
  await until(() => evaluate(`localNode('status').textContent.includes('步骤 1 / 3 · 用例失败') &&
    localNode('status').textContent.includes('未执行 2 步') && !localNode('run').disabled`), 'login cannot inflate the step count');
  assert.ok(await evaluate(`localNode('status').textContent.includes('指定 USB · 实际连接 USB · RDP')`));
  assert.deepEqual(await evaluate(`Array.from(localNode('results').querySelectorAll('summary'), row=>row.textContent)`),
    ['登录桌面 · 通过','打开画板 · 失败','选择画笔 · 未执行','画一条线 · 未执行']);
  assert.ok(await evaluate(`localNode('history-list').textContent.includes('步骤 1 / 3 · 用例失败') &&
    localNode('history-list').textContent.includes('b'.repeat(12))`), 'the open history row must follow the live step count and final verdict');
  if (saveScreenshot) await saveScreenshot('team-visual-stopped.png');
  assert.equal(await evaluate("localNode('app').value"), '');
  await evaluate(`teamFixture.loseReply=false;localNode('history').click();
    localNode('app').value=' 画板示例 2.0 ';localNode('app').dispatchEvent(new Event('input',{bubbles:true}));
    localNode('run').click();localNode('run').click()`);
  await until(() => evaluate(`localNode('status').textContent.includes('步骤 3 / 3 · 用例通过')`), 'same definition without login');
  const localRuns = await evaluate('teamFixture.localRuns');
  assert.equal(localRuns.length,2);
  assert.equal(localRuns[1].stage,'team-desktop');
  assert.ok(!('desktop_transport' in localRuns[1]));
  assert.equal(localRuns[1].preferred_app,'画板示例 2.0');
  assert.ok(await evaluate(`localNode('status').textContent.includes('目标应用 画板示例 2.0')`));
  assert.equal(localRuns[1].visual_sha256,localRuns[0].visual_sha256);
  assert.ok(!('login_account_revision' in localRuns[1]));
  assert.equal(await evaluate('teamFixture.starts.length'),previousStarts);
  await evaluate(`teamFixture.stale=true;localNode('run').click()`);
  await until(() => evaluate(`localNode('status').textContent.includes('团队用例版本已变化')`), 'stale reference');
  // A direct selection of the pinned definition needs a true marker too.
  // Reading the catalogue never starts another test.
  for (const [input,noCode] of [[null,false],['true',false],[true,true],[true,false]]) {
    const blocked=input!==true || noCode;
    await evaluate(`teamFixture.pinyin=true;teamFixture.noCode=${noCode};teamFixture.input=${JSON.stringify(input)};teamNode('tab').click();teamSearch('拼音')`);
    await until(() => evaluate(`teamNode('list').textContent.includes('拼音专项')`), 'Pinyin selection');
    await evaluate(`teamNode('list').querySelector('button').click()`);
    await until(() => evaluate(`teamNode('detail').textContent.includes('检查输入') && teamNode('local-visual')?.checkVisibility()`),
      'reviewed Pinyin definition, input='+input+', code omitted='+noCode);
    await evaluate(`teamNode('local-visual').click()`);
    await until(() => evaluate(`localNode('case').value==='TX-4931' && localNode('login-first')?.checkVisibility()`),
      'read Pinyin catalogue');
    assert.equal(await evaluate(`localNode('run').disabled`),blocked);
    assert.equal(await evaluate(`localNode('launch').textContent.includes('当前工位无法核验拼音输入')`),blocked);
  }
  assert.deepEqual(await evaluate('[teamFixture.starts.length,teamFixture.localRuns.length]'),[previousStarts,3]);
  await evaluate(`teamFixture.pinyin=false;teamNode('tab').click();teamSearch('')`);
  await until(() => evaluate(`teamNode('list').textContent.includes('画板绘制直线')`), 'return to original case');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('button[type=submit]')?.checkVisibility()`), 'platform executor still available');
  await evaluate(`teamNode('detail').querySelector('form').requestSubmit()`);
  assert.equal(await evaluate('teamFixture.starts.at(-1).visual_sha256'),localRuns[0].visual_sha256);
  assert.deepEqual(await evaluate('[teamFixture.starts.length,teamFixture.localRuns.length]'),[previousStarts+1,3]);
  return {pinyin_input_selection:true, same_visual_definition:true, local_step_outcomes:true, local_login_separate:true, local_lost_reply:true,
    personal_job_and_round_logs:true, personal_receipt_link:true, server_paging:true, stale_list_and_detail_ignored:true, exact_team_scope:true,
    acknowledged_launch_clears_request:true, next_launch_available:true, retired_retry_blocked:true};
};
