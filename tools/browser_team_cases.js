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
    const fixture = window.teamFixture = {queries:[], starts:[], confirmations:[], denied:[], access:false, localRuns:[], offline:scoped};
    const projects = [{code:'K1', name:'工程样机'}, {code:'K3', name:'K3'}];
    const previous = '9'.repeat(32);
    if (!scoped) sessionStorage.setItem('decklab-visual-run:' + scope.serial, previous);
    const visual = {...catalogue[0], name:'画板绘制直线', required_system:'debian',required_desktop:'gnome', script_sha256:undefined, execution_mode:'ai_visual',
      review_status:2, reviewed:true, target:'desktop', desktop_access:'allowed', visual_sha256:'b'.repeat(64),
      steps:[{command:'打开画板',expected:'画板已打开'},{command:'选择画笔',expected:'画笔可用'},
        {command:'画一条线',expected:'出现直线'}]};
    const pinyin = {...visual, id:4931, code:'OS_DEBIAN_FCITX_0001', name:'拼音专项', projects_explicit:true,
      project:'K3', projects:[{code:'K3'}], visual_sha256:'500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a',
      steps:Array.from({length:10},()=>({command:'模拟操作',expected:'检查输入'}))};
    const migrated = {...pinyin,id:4990,code:'DEBIAN_OS_DEBIAN_FCITX_0001',project:'Debian',projects:[{code:'Debian'}],
      visual_sha256:'ea7666cfa6073c6a6d5fc775eb9e91eef6bd9bc90a618558ce4b61529a5e0c83'};
    const pinyinDefinition = () => {
      const item=fixture.pinyin===4990 ? migrated : pinyin;
      return fixture.noCode ? {...item,code:undefined} : item;
    };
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
      if (url.pathname === '/api/settings' && fixture.offline && options?.method === 'POST') {
        const {action} = JSON.parse(options.body);
        if (scoped || action !== 'titanx-status') return deny();
        fixture.setupOpened = true;
        return Promise.resolve(Response.json({error:'模拟工位未接入'}, {status:409}));
      }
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
          if (fixture.detailError) return Promise.resolve(Response.json({
            error:fixture.detailError === 409 ? '当前板卡连接已变化' : '权限已变化'}, {status:fixture.detailError}));
          if (fixture.offline) return Promise.resolve(Response.json({configured:false}));
          if (fixture.pinyin && params.id === String(fixture.pinyin)) return Promise.resolve(Response.json({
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
        if (fixture.offline) return Promise.resolve(Response.json({configured:false}));
        if (fixture.firstError) return Promise.resolve(Response.json({error:fixture.firstError}, {status:502}));
        if (fixture.catalogueFailure) return Promise.resolve(Response.json({error:'用例列表读取失败'}, {status:502}));
        const items = params.name === '没有结果' ? [] : fixture.pinyin ? [pinyinDefinition()] : fixture.visual ? [visual, catalogue[1]] :
          params.name === '22' ? [catalogue[21]] : params.name === '第二次' ? catalogue.slice(0,4) : catalogue;
        const size = scoped || params.name === '第二次' ? 2 : params.name === '接口' ? 11 : 20;
        const page = Number(params.page);
        const result = {configured:true,personal:!fixture.legacyList,page,page_size:size,total:items.length,
          cases:items.slice((page-1)*size,page*size)};
        if (scoped) result.cases = result.cases.map((row,i) => ({
          id:row.id, code:row.code, name:row.name, automated:row.automated, execution_mode:row.execution_mode,
          review_status:null, effective:i===0,
        }));
        if (scoped || fixture.projectMode) {
          const project = params.project || (params.key ? 'K3' : 'K1');
          if (fixture.projectError)
            return Promise.resolve(Response.json({error:'项目不可用'}, {status:fixture.projectError}));
          Object.assign(result,{project,projects},fixture.projectReply);
          result.cases = result.cases.map(row => ({...row, name:project + ' · ' + row.name}));
          if (fixture.delayProject === project) return new Promise(resolve => {
            fixture.finishProject = () => {
              fixture.aborted = options.signal.aborted;
              resolve(Response.json(result));
            };
          });
        }
        if (params.name === '第一次') return new Promise(resolve => {
          fixture.finishPreviousSearch = () => resolve(Response.json({...result,cases:[catalogue[7]]}));
        });
        return Promise.resolve(Response.json(result));
      }
      if (url.pathname === '/api/visual-case-catalog') return Promise.resolve(Response.json({
        desktop_available:fixture.worker,
        ...(fixture.fixed && {initial_user_supported:true,test_user:'bianbu'}),
        can_edit:true, desktop_usb_supported:true, pinyin_input_supported:fixture.input, revision:'fixture-catalogue', cases:[login,{session:'desktop',id:'DESKTOP',title:'内置桌面用例'}]}));
      if (url.pathname === '/api/visual-login-account') {
        fixture.accountQuery = Object.fromEntries(url.searchParams);
        return Promise.resolve(Response.json({password_saved:true, can_edit:true, revision:'c'.repeat(64),
          ...(fixture.fixed && {source:'titanx',username:'bianbu',can_start_login:true})}));
      }
      if (url.pathname === '/api/visual-case-run') {
        if (fixture.fixed && url.searchParams.get('run_id') === 'd'.repeat(32)) {
          fixture.checkedSetup = true;
          return Promise.resolve(Response.json({run_id:'d'.repeat(32),board:scope,stage:'initial-user',state:'failed',
            title:'创建首个用户',initial_user:{state:'not_started',submission_started:false},cases:[],results:[]}));
        }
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
          if (fixture.fixed) {
            local.test_setup = {run_id:'d'.repeat(32)};
            local.initial_user_desktop_exit = {state:'unconfirmed',empty_confirmed:false};
          }
          if (fixture.loseReply) return Promise.reject(new Error('模拟回执丢失'));
        }
        if (!local || (url.searchParams.has('run_id') && url.searchParams.get('run_id') !== local.run_id)) return deny();
        if (fixture.finished) {
          const signIn = local.stage === 'team-login-desktop';
          local.state = 'completed';
          if (fixture.fixed) {
            local.initial_user_desktop_exit = {state:'logged_out',empty_confirmed:true};
            local.login = {desktop_handoff:{session:'fixture-session',boot_id:'00000000-0000-0000-0000-000000000000'}};
          }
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
    await until(() => evaluate("teamNode('status')?.textContent.includes('联系工位管理员') && !!teamNode('retry')"),
      'a disconnected station offers a manual refresh to a board maintainer');
    assert.ok(await evaluate("!teamNode('connect') && !document.getElementById('team-lookup') && !teamNode('search')"));
    await evaluate("teamFixture.offline = false; teamNode('retry').click()");
    await until(() => evaluate(`teamNode('tab').getAttribute('aria-pressed') === 'true' &&
      teamNode('list').querySelectorAll('button').length === 2`), 'board-scoped team catalogue opens directly');
    assert.deepEqual(await evaluate(`[teamNode('group') === null, document.getElementById('titanx-setup-open').hidden,
      document.getElementById('board-tests-new-case') === null, document.getElementById('board-tests-local-tab').textContent]`),
    [true,true,false,'本地调试']);
    assert.ok(await evaluate("!!document.getElementById('team-new') && !!document.getElementById('team-lookup')"),
      'maintainers can author shared definitions');
    assert.equal(await evaluate("teamNode('project-filter')?.value"),'K3');
    await evaluate(`const project = teamNode('project-filter'); project.value = 'K1';
      project.dispatchEvent(new Event('change',{bubbles:true}));`);
    await until(() => evaluate("teamNode('list').textContent.includes('K1 · ')"),'project search keeps the granted board');
    assert.deepEqual(await evaluate("Array.from(teamNode('list').querySelectorAll('small span:last-child'),s=>s.textContent)"),
      ['已生效','未生效'],'list shows activation independently of automation and review status');
    assert.equal(await evaluate(`!!document.querySelector('#b-station-cases,#team-open-station')`),false,
      'a board grant cannot launch station-wide tests');
    await evaluate(`teamFixture.override={execution_mode:'script',target:'pc',pc_shell_access:'allowed',effective:true,reviewed:false,review_status:1,
      script_sha256:'a'.repeat(64),device_code:'pc-demo:2'}; teamNode('list').querySelector('button').click()`);
    await until(() => evaluate("document.getElementById('team-view-host-script')?.checkVisibility()"), 'preview host script');
    assert.equal(await evaluate("teamNode('detail').querySelector('.case-title span').textContent"),'已生效');
    await evaluate("document.getElementById('team-view-host-script').click()");
    await until(() => evaluate("teamNode('detail').textContent.includes('echo sample')"), 'verify host script');
    assert.deepEqual(await evaluate(`(() => {
      const input = teamNode('detail').querySelector('input[name="rounds"]');
      const valid = [500,1000,1001].map(n => {input.value = String(n); return input.checkValidity();});
      input.value = '1';
      return valid;
    })()`), [true,true,false], 'the active personal host script supports long plans');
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
    assert.deepEqual(queries.filter(item => ['cases','detail'].includes(item.view)).map(({view,key,serial,connection_id,project}) =>
      [view,key,serial,connection_id,project]), [['cases',boardKey,serial,connection,undefined],['cases',boardKey,serial,connection,undefined],
        ['cases',boardKey,serial,connection,'K1'],
        ['detail',boardKey,serial,connection,undefined],['detail',boardKey,serial,connection,undefined]]);
    assert.equal(starts.length,1);
    const {key, serial: submittedSerial, connection_id, source, kind, rounds} = starts[0];
    assert.equal('project' in starts[0],false,'browsing a project cannot set the execution project');
    assert.deepEqual([key,submittedSerial,connection_id,source,kind,rounds],
      [boardKey,serial,connection,'titanx','board-test',2]);
    return {maintenance_catalogue:true, station_settings_hidden:true, exact_team_scope:true, scoped_task_receipt:true};
  }
  await evaluate(`teamFixture.firstError='无法读取 TitanX 用例列表，请核对项目和用例查询权限，或按编号查看用例';
    teamNode('tab').click();`);
  await until(() => evaluate("teamNode('status')?.textContent.includes('核对项目') && !!teamNode('retry')"),
    'old workstation returning a lookup hint before confirming personal access');
  assert.ok(await evaluate(`!teamNode('status').textContent.includes('按编号') && !document.getElementById('team-lookup') &&
    document.getElementById('board-tests-team-results').textContent.includes('工位接入')`));
  await evaluate("delete teamFixture.firstError; teamNode('retry').click()");
  await until(() => evaluate(`!teamNode('group') &&
    teamNode('status').textContent.includes('1 / 2')`), 'initial team catalogue');
  assert.equal(await evaluate("teamNode('project-filter') === null"),true,'old servers keep unfiltered search');
  await checkProjectFilter({evaluate,until,rpc,saveScreenshot,boardKey,serial,connection});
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
  await evaluate(`teamFixture.override={desktop_available:false,runnable:false};teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').textContent.includes('此工位尚未安装桌面组件') &&
    !teamNode('local-visual') && !teamNode('detail').querySelector('.team-run-actions')`), 'missing worker preserves review and disables both launches');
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
  for (const [id,input,noCode,worker] of [[4990,null,false],[4990,'true',false],[4990,true,true],
    [4990,true,false,false],[4990,true,false],[4931,true,true],[4931,true,false]]) {
    const blocked=input!==true || noCode;
    await evaluate(`teamFixture.worker=${worker}`);
    await evaluate(`teamFixture.pinyin=${id};teamFixture.noCode=${noCode};teamFixture.input=${JSON.stringify(input)};teamNode('tab').click();teamSearch('拼音')`);
    await until(() => evaluate(`teamNode('list').textContent.includes('拼音专项')`), 'Pinyin selection');
    await evaluate(`teamNode('list').querySelector('button').click()`);
    await until(() => evaluate(`teamNode('detail').textContent.includes('检查输入') && teamNode('local-visual')?.checkVisibility()`),
      'reviewed Pinyin definition, input='+input+', code omitted='+noCode);
    await evaluate(`teamNode('local-visual').click()`);
    await until(() => evaluate(`localNode('case').value==='TX-${id}' && localNode('login-first')?.checkVisibility()`),
      'read Pinyin catalogue');
    assert.equal(await evaluate(`localNode('run').disabled`),blocked || worker===false);
    assert.equal(await evaluate(`localNode('launch').textContent.includes('此工位尚未安装桌面组件')`),worker===false);
    assert.equal(await evaluate(`localNode('launch').textContent.includes('当前工位无法核验拼音输入')`),blocked);
  }
  assert.deepEqual(await evaluate('[teamFixture.starts.length,teamFixture.localRuns.length]'),[previousStarts,3]);
  await evaluate(`teamFixture.pinyin=false;teamFixture.fixed=true;teamFixture.stale=false;teamNode('tab').click();teamSearch('')`);
  await until(() => evaluate(`teamNode('list').textContent.includes('画板绘制直线')`), 'return to original case');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('button[type=submit]')?.checkVisibility()`), 'platform executor still available');
  await evaluate(`teamNode('local-visual').click()`);
  await until(() => evaluate(`localNode('login-first')?.checked && !localNode('run').disabled &&
    localNode('launch').textContent.includes('bianbu')`), 'automatic test user on an unchanged TitanX case');
  assert.ok(await evaluate(`!localNode('usb') && !localNode('login-password') && teamFixture.localRuns.length===3`));
  await evaluate(`teamFixture.finished=false;localNode('run').click();localNode('run').click()`);
  await until(() => evaluate(`localNode('status').textContent.includes('正在准备测试用户')`), 'preparing test user');
  assert.doesNotMatch(await evaluate(`localNode('status').textContent`), /退出未确认|已核实组末|正在登录/);
  await evaluate('teamFixture.finished=true');
  await until(() => evaluate(`localNode('status').textContent.includes('用例失败') &&
    localNode('status').textContent.includes('已核实组末无用户桌面')`), 'case result and confirmed logout');
  assert.doesNotMatch(await evaluate(`localNode('status').textContent`), /已完成|bbbbbbbb|fixture-session|退出未确认/);
  assert.ok(await evaluate(`localNode('run-id').closest('details:not([open])').textContent.includes('b'.repeat(64))`));
  await until(() => evaluate(`!!Array.from(document.querySelectorAll('button')).find(b=>b.textContent==='查看首用户记录' && b.checkVisibility())`),
    'independent setup receipt available from business run');
  const {run_id:newID,client_id:newClient,source:newSource,...automatic} = await evaluate('teamFixture.localRuns.at(-1)');
  assert.notEqual(newID,localId);
  assert.deepEqual(automatic,localRequest, 'same TitanX reference, same launch parameters, no credentials');
  if (saveScreenshot) await saveScreenshot('team-visual-test-login.png');
  await evaluate(`Array.from(document.querySelectorAll('button')).find(b=>b.textContent==='查看首用户记录' && b.checkVisibility()).click()`);
  await until(() => evaluate('teamFixture.checkedSetup'), 'look up the original first user run');
  await evaluate(`teamNode('tab').click();teamSearch('')`);
  await until(() => evaluate(`teamNode('list').textContent.includes('画板绘制直线')`), 'return to platform');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('button[type=submit]')?.checkVisibility()`), 'platform after setup readback');
  await evaluate(`teamNode('detail').querySelector('form').requestSubmit()`);
  assert.equal(await evaluate('teamFixture.starts.at(-1).visual_sha256'),localRuns[0].visual_sha256);
  assert.deepEqual(await evaluate('[teamFixture.starts.length,teamFixture.localRuns.length]'),[previousStarts+1,4]);
  return {project_filter:true, pinyin_input_selection:true, same_visual_definition:true, automatic_test_login:true, local_step_outcomes:true, local_login_separate:true, local_lost_reply:true,
    personal_job_and_round_logs:true, personal_receipt_link:true, server_paging:true, stale_list_and_detail_ignored:true, exact_team_scope:true,
    acknowledged_launch_clears_request:true, next_launch_available:true, retired_retry_blocked:true};
};

async function checkProjectFilter({evaluate,until,rpc,saveScreenshot,boardKey,serial,connection}) {
  const active = "teamNode('project-filter')";
  const ready = (project,page = 1) => until(() => evaluate(`${active}?.value === '${project}' &&
    teamNode('status').textContent.includes('${page} / 2') && teamNode('list').textContent.startsWith('${project} · ')`),
    'list for ' + project + ' page ' + page);
  await evaluate(`teamFixture.projectMode = true; teamSearch('');
    window.teamProject = code => {
      ${active}.value = code;
      ${active}.dispatchEvent(new Event('change',{bubbles:true}));
    }`);
  await ready('K3');
  assert.deepEqual(await evaluate('teamFixture.queries.at(-1)'),
    {key:boardKey,serial,connection_id:connection,view:'cases',page:'1',name:''},'let the service select for this board');
  await evaluate("teamFixture.projectReply={projects:[{code:'K3',name:'K3'}]}; teamSearch('')");
  await until(() => evaluate(`${active}?.options.length === 1 && ${active}.value === 'K3' &&
    teamNode('list').textContent.startsWith('K3 · ')`),'one available project needs no manual selection');
  await evaluate("delete teamFixture.projectReply; teamSearch('')");
  await until(() => evaluate(`${active}?.options.length === 2 && !!teamNode('list').children.length`),'project list refreshed');
  await evaluate("teamProject('K1'); teamSearch('第二次')");
  await ready('K1');
  await evaluate("teamNode('next').click()");
  await ready('K1',2);
  assert.deepEqual(await evaluate('teamFixture.queries.at(-1)'),
    {key:boardKey,serial,connection_id:connection,view:'cases',page:'2',name:'第二次',project:'K1'});
  await evaluate("teamFixture.delayProject = 'K3'; teamProject('K3'); teamProject('K1')");
  await ready('K1');
  await evaluate("teamFixture.finishProject(); delete teamFixture.delayProject");
  await ready('K1');
  assert.equal(await evaluate('teamFixture.aborted'),true,'the previous list read was cancelled');

  for (const broken of [{project:'K3'}, {projects:[]}, {projects:[{code:'K1',name:'a'},{code:'K1',name:'b'}]},
    {projects:[{code:'K1',name:'a'},{code:'invalid project',name:'b'}]}, null]) {
    await evaluate(`teamFixture.projectMode = ${!!broken}; teamFixture.projectReply = ${JSON.stringify(broken)}; teamSearch('')`);
    await until(() => evaluate("teamNode('status').textContent.includes('所选项目不符') && !teamNode('list').children.length"),
      'do not substitute cases from another project or a legacy server');
  }
  await evaluate("delete teamFixture.projectReply; teamFixture.projectMode = true; teamFixture.projectError = 409; teamSearch('')");
  await until(() => evaluate("teamNode('status').textContent.includes('项目不可用')"),'project disappeared');
  await evaluate("delete teamFixture.projectError; teamNode('retry').click()");
  await ready('K3');
  assert.equal(await evaluate("'project' in teamFixture.queries.at(-1)"),false,'retry refreshes available projects');
  await evaluate("teamSearch('没有结果')");
  await until(() => evaluate("teamNode('status').textContent.includes('可切换项目') && !teamNode('list').children.length"),
    'distinguish an empty project from a service error');
  await evaluate("teamFixture.projectError = 403; teamSearch('')");
  await until(() => evaluate(`!${active} && !teamNode('list').children.length && !!teamNode('retry')`),'no stale choices after denial');
  await evaluate("delete teamFixture.projectError; teamNode('retry').click()");
  await ready('K3');

  for (const status of [401,403]) {
    await evaluate("teamFixture.detailError = " + status + "; teamNode('list').querySelector('button').click()");
    await until(() => evaluate("teamNode('status')?.textContent.includes('权限已变化') && !!teamNode('retry')"),
      'detail access revoked after a successful list read');
    assert.ok(await evaluate(`!teamNode('project-filter') && !teamNode('list').children.length && teamNode('detail').hidden &&
      !document.getElementById('team-lookup') && !document.getElementById('team-new')`));
    await evaluate("delete teamFixture.detailError; teamNode('retry').click()");
    await ready('K3');
    assert.equal(await evaluate("'project' in teamFixture.queries.at(-1)"),false);
  }
  await evaluate("teamFixture.offline = true; teamNode('list').querySelector('button').click()");
  await until(() => evaluate("teamNode('connect')?.checkVisibility() && !teamNode('project-filter')"),
    'a disconnect during the detail read replaces the stale catalogue');
  await evaluate("teamFixture.offline = false; teamNode('tab').click()");
  await ready('K3');

  assert.ok(await evaluate("!!document.getElementById('team-open-station')"),'owner can switch to station');
  await evaluate("teamFixture.delayProject = 'K3'; teamSearch('22'); document.getElementById('team-open-station').click()");
  await ready('K1');
  await evaluate("teamFixture.finishProject(); delete teamFixture.delayProject");
  await ready('K1');
  assert.deepEqual(await evaluate('teamFixture.queries.at(-1)'),{page:'1',name:''},'station drops previous board and filter');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await evaluate("document.getElementById('board-tests-close').click()");
  await until(() => evaluate("!document.getElementById('board-tests-dialog').open"),'close first station view');
  await evaluate("teamFixture.firstError='无法读取 TitanX 用例列表，请核对项目和用例查询权限'; document.getElementById('b-station-cases').click()");
  await until(() => evaluate("teamNode('status')?.textContent.includes('核对项目') && !!teamNode('retry')"),'first station read fails');
  assert.ok(await evaluate(`!document.getElementById('team-lookup') && !teamNode('project-filter') &&
    document.getElementById('case-new-offline').textContent === '新建本地用例'`));
  if (saveScreenshot) await saveScreenshot('titanx-first-error.png');
  await evaluate("teamFixture.firstError='无法连接 TitanX MCP，请检查工位网络和 TitanX 服务地址'; teamNode('retry').click()");
  await until(() => evaluate("teamNode('status')?.textContent.includes('检查工位网络和 TitanX 服务地址') && !!teamNode('retry')"),
    'an unreachable TitanX service offers a connection check');
  if (saveScreenshot) await saveScreenshot('titanx-unreachable.png');
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await until(() => evaluate("teamNode('status')?.textContent.includes('Check the workstation network and the TitanX service URL')"),
    'localized connection check');
  if (saveScreenshot) await saveScreenshot('titanx-unreachable-en.png');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await until(() => evaluate("teamNode('status')?.textContent.includes('检查工位网络')"), 'restore connection check locale');
  await evaluate("delete teamFixture.firstError; teamFixture.offline = true; teamNode('retry').click()");
  await until(() => evaluate("teamNode('connect')?.checkVisibility()"),'a station owner can connect directly without a board');
  assert.ok(await evaluate("!teamNode('search') && !teamNode('next').checkVisibility() && !document.getElementById('team-lookup')"));
  if (saveScreenshot) await saveScreenshot('titanx-first-setup.png');
  await rpc('Emulation.setDeviceMetricsOverride',{width:320,height:568,deviceScaleFactor:1,mobile:true});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await until(() => evaluate("teamNode('connect').textContent === 'Connect TitanX'"),'localized setup action');
  assert.ok(await evaluate(`[teamNode('connect'),document.getElementById('case-new-offline'),teamNode('status')].every(node => {
    const r=node.getBoundingClientRect(); return r.left >= 0 && r.right <= innerWidth && r.bottom <= innerHeight;
  })`),'setup and local actions fit a narrow phone');
  if (saveScreenshot) await saveScreenshot('titanx-first-setup-en.png');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await until(() => evaluate("teamNode('connect').textContent === '接入 TitanX'"),'restore setup locale');
  await evaluate("document.getElementById('case-new-offline').click()");
  assert.ok(await evaluate("document.getElementById('case-start-title').textContent==='新建本地用例' && !document.getElementById('case-start-team')"));
  await evaluate("document.getElementById('case-start').close(); teamNode('connect').click()");
  await until(() => evaluate("document.getElementById('titanx-setup').open && teamFixture.setupOpened"),'open setup without submitting credentials');
  await evaluate("document.getElementById('titanx-setup').close(); teamFixture.offline = false; teamNode('tab').click()");
  await ready('K1');
  assert.equal(await evaluate("teamFixture.denied.length"),0,'setup only reads status');
  for (const [width,height] of [[390,844],[320,640]]) {
    await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:true});
    await evaluate("teamProject('K3'); teamSearch('接口')");
    await ready('K3');
    assert.ok(await evaluate(`[${active},teamNode('name'),teamNode('list'),teamNode('next')].every(element => {
      const rect = element.getBoundingClientRect();
      return rect.width > 0 && rect.height >= 32 && rect.left >= 0 && rect.right <= innerWidth && rect.bottom <= innerHeight;
    }) && !document.getElementById('team-detail-prompt').checkVisibility() &&
      teamNode('list').clientHeight > innerHeight * .4`),'use the mobile screen for the list at ' + width);
    if (saveScreenshot) await saveScreenshot('titanx-project-' + width + '.png');
    await evaluate("teamNode('next').click()");
    await ready('K3',2);
    const position = await evaluate(`(() => {
      const row = teamNode('list').querySelectorAll('button')[5];
      row.scrollIntoView({block:'center'});
      const {x,y,width,height} = row.getBoundingClientRect();
      return [teamNode('list').scrollTop, teamFixture.queries.length, x+width/2, y+height/2];
    })()`);
    assert.ok(position[0] > 0);
    for (const type of ['mousePressed','mouseReleased'])
      await rpc('Input.dispatchMouseEvent',{type,button:'left',clickCount:1,x:position[2],y:position[3]});
    await until(() => evaluate("teamNode('detail').querySelector('h3')?.textContent === '接口检查 17'"),'open list row');
    assert.ok(await evaluate(`teamNode('back').checkVisibility() && !teamNode('list').checkVisibility() &&
      !('project' in teamFixture.queries.at(-1))`),'only the detail is visible');
    if (saveScreenshot) await saveScreenshot('titanx-detail-' + width + '.png');
    if (width === 390) await evaluate("teamNode('back').click()");
    else for (const type of ['keyDown','keyUp'])
      await rpc('Input.dispatchKeyEvent',{type,key:'Escape',code:'Escape',windowsVirtualKeyCode:27});
    await until(() => evaluate("teamNode('list').checkVisibility()"),'back to mobile list');
    await ready('K3',2);
    assert.deepEqual(await evaluate(`[teamNode('list').checkVisibility(),teamNode('list').scrollTop,
      teamFixture.queries.length,teamNode('name').value,document.activeElement.getAttribute('aria-current')]`),
      [true,position[0],position[1]+1,'接口','true'],'back restores page, query, row focus and scroll with no new list request');
    await evaluate("teamNode('list').querySelectorAll('button')[9].click()");
    await until(() => evaluate("teamNode('back').checkVisibility() && teamNode('detail').getAttribute('aria-busy') === 'true'"),
      'open a pending detail');
    await evaluate("teamNode('back').click(); teamProject('K1'); teamFixture.finishPreviousDetail()");
    await ready('K1');
    assert.ok(await evaluate("teamNode('list').checkVisibility() && !teamNode('detail').checkVisibility()"),
      'a stale detail does not reopen over another project');
  }
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await until(() => evaluate(`${active}.parentElement.textContent.includes('Filter by project')`),'localized filter');
  assert.ok(await evaluate(`teamNode('tab').textContent === 'In TitanX' && teamNode('search').querySelector('button').textContent === 'Search' &&
    teamNode('status').textContent === 'Page 1 of 2 · 22 cases' && ${active}.selectedOptions[0].textContent === 'K1 · 工程样机' &&
    [teamNode('search'),teamNode('list'),document.getElementById('board-tests-dialog')]
      .every(node => node.scrollWidth <= node.clientWidth + 1)`),'narrow English UI preserves project names and fits the screen');
  if (saveScreenshot) await saveScreenshot('titanx-project-320-en.png');
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate("document.getElementById('board-tests-close').click()");
  await until(() => evaluate("!document.getElementById('board-tests-dialog').open"),'close station cases');
  await evaluate("document.getElementById('b-board-tests').click()");
  await until(() => evaluate("document.getElementById('board-tests-dialog').open"),'reopen board cases');
  await evaluate("teamNode('tab').click()");
  await ready('K3');
  assert.equal(await evaluate("'project' in teamFixture.queries.at(-1)"),false,'fresh board default');
  await evaluate("teamFixture.projectMode = false; teamSearch('')");
  await until(() => evaluate("!!teamNode('retry')"),'unsupported previously selected project');
  await evaluate("teamNode('retry').click()");
  await until(() => evaluate(`!${active} && teamNode('list').children.length === 20`),'explicit reset on downgrade');
  await evaluate("teamFixture.projectMode = true; teamSearch('')");
  await ready('K3');
  await evaluate("teamFixture.detailError = 409; teamNode('list').querySelector('button').click()");
  await until(() => evaluate("teamNode('status')?.textContent.includes('重新打开用例库')"),
    'connection changed on the server before the next device poll');
  assert.ok(await evaluate(`!teamNode('retry') && !teamNode('project-filter') && !teamNode('list').children.length &&
    !document.getElementById('team-lookup') && document.getElementById('titanx-setup-open').hidden`));
  await evaluate("delete teamFixture.detailError; teamFixture.projectMode = false; document.getElementById('board-tests-close').click()");
  await until(() => evaluate("!document.getElementById('board-tests-dialog').open"),'close stale board library');
  await evaluate("document.getElementById('b-board-tests').click()");
  await until(() => evaluate("document.getElementById('board-tests-dialog').open"),'reopen with fresh board identity');
  await evaluate("teamNode('tab').click()");
  await until(() => evaluate("teamNode('list').children.length === 20 && !document.getElementById('titanx-setup-open').hidden"),
    'stale project and denial no longer present');
  assert.deepEqual(await evaluate('[teamFixture.starts.length,teamFixture.localRuns.length]'),[0,0]);
}
