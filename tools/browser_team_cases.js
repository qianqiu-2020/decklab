'use strict';
const assert = require('node:assert/strict');

module.exports = async function teamCases({evaluate, rpc, until, boardKey, serial, connection, scoped = false, saveScreenshot}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    const scoped = ${scoped};
    const scope = ${JSON.stringify({key:boardKey, serial, connection_id:connection})};
    const members = Array.from({length:22}, (_, i) => ({id:i+1, name:'接口检查 ' + String(i+1).padStart(2,'0'),
      code:'CASE-' + (i+1), automated:true, review_status:0, runnable:true, order:i+1, times:2,
      prerequisite:'已准备测试设备', steps:[{command:'echo ready',expected:'ready'}]}));
    const fixture = window.teamFixture = {queries:[], starts:[], confirmations:[], denied:[], access:false};
    const task = {id:'team-fixture', kind:'team-plan', state:'completed', progress:{total:2},
      result:{source:'titanx', case_name:members[21].name, completed_rounds:2, platform_device:'test-board',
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
        return Response.json({...await response.json(), maintenance_browser_session:true, board_recovery_authorized:false,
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
        if (scoped && (!['cases','detail','round'].includes(params.view)
            || Object.entries(scope).some(([key,value]) => params[key] !== value))) return deny();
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
        if (params.view === 'groups') return Promise.resolve(Response.json({configured:true,
          personal:fixture.personal, groups:fixture.personal ? [] : [{id:3,name:'接口回归'}]}));
        if (params.view === 'members') return Promise.resolve(Response.json({configured:true,members}));
        if (params.view === 'detail') {
          const data = {mapped:true,case:members[Number(params.id)-1]};
          if (params.id === '21') return new Promise(resolve => {
            fixture.finishPreviousDetail = () => resolve(Response.json(data));
          });
          return Promise.resolve(Response.json(data));
        }
        if (params.view === 'retry') {
          return Promise.resolve(Response.json({mapped:true,case:members[21],retry_of:{...params,round:3},
            adb_receipts:[{id:'fixture-old-adb',round:3,state:'failed',exit_code:2,command_id:'original-command'}]}));
        }
        if (params.view === 'round') return Promise.resolve(Response.json({round:{},commands:[],logs:[]}));
        if (fixture.catalogueFailure) return Promise.resolve(Response.json({error:'用例列表读取失败'}, {status:502}));
        const result = {configured:true,personal:fixture.personal,page:Number(params.page),page_size:2,total:4,cases:members.slice(0,2)};
        if (params.name === '第一次') return new Promise(resolve => {
          fixture.finishPreviousSearch = () => resolve(Response.json({...result,cases:[members[7]]}));
        });
        return Promise.resolve(Response.json(result));
      }
      if (url.pathname === '/api/task-start') {
        fixture.starts.push(JSON.parse(options.body));
        task.result.personal = !!fixture.personal;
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
    [true,true,true,'本地用例']);
    assert.equal(await evaluate(`document.getElementById('board-tests-personal-logs').childElementCount`), 0,
      'owner plan log lookup is unavailable in a scoped session');
    await evaluate(`teamNode('list').querySelector('button').click()`);
    await until(() => evaluate(`teamNode('detail').querySelector('form')?.checkVisibility()`), 'scoped launch form');
    await evaluate(`const form = teamNode('detail').querySelector('form');
      form.elements.namedItem('rounds').value = '2'; form.requestSubmit();`);
    await until(() => evaluate(`document.getElementById('board-tests-local-tab').getAttribute('aria-pressed') === 'true' &&
      document.getElementById('board-tests-result').textContent.includes('任务 19')`), 'scoped task receipt in run history');
    const {queries, starts, denied} = await evaluate('teamFixture');
    assert.deepEqual(denied, []);
    assert.deepEqual(queries.filter(item => item.view !== 'round').map(({view, key, serial, connection_id}) =>
      [view,key,serial,connection_id]), [['cases',boardKey,serial,connection],['detail',boardKey,serial,connection]]);
    assert.equal(starts.length,1);
    const {key, serial: submittedSerial, connection_id, source, kind, rounds} = starts[0];
    assert.deepEqual([key,submittedSerial,connection_id,source,kind,rounds],
      [boardKey,serial,connection,'titanx','board-test',2]);
    return {maintenance_catalogue:true, station_settings_hidden:true, exact_team_scope:true, scoped_task_receipt:true};
  }
  await evaluate(`teamNode('tab').click();`);
  await until(() => evaluate(`Boolean(teamNode('group').querySelector('option[value="3"]')) &&
    teamNode('status').textContent.includes('1 / 2')`), 'initial team catalogue');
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

  await evaluate(`teamFixture.personal = true; teamSearch('个人');`);
  const logs = "document.querySelector('.tx-personal-logs')";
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
  await evaluate(`teamFixture.personal = false; teamSearch('');`);
  await until(() => evaluate(`!${logs} && Boolean(teamNode('group'))`), 'leave personal log view');
  await evaluate(`teamSearch(''); teamNode('group').value = '3';
    teamNode('group').dispatchEvent(new Event('change',{bubbles:true}));`);
  await until(() => evaluate(`teamNode('status').textContent.includes('22 项用例')`), 'group members');
  assert.equal(await evaluate(`teamNode('list').querySelectorAll('button').length`), 20);
  await evaluate(`teamSearch('22');`);
  await until(() => evaluate(`teamNode('list').querySelectorAll('button').length === 1 &&
    teamNode('list').textContent.includes('接口检查 22')`), 'group name filter');
  await evaluate(`teamSearch('');`);
  await until(() => evaluate(`teamNode('list').querySelectorAll('button').length === 20`), 'group filter cleared');
  await evaluate(`teamNode('next').click()`);
  await until(() => evaluate(`teamNode('status').textContent.includes('2 / 2') &&
    teamNode('list').querySelectorAll('button').length === 2`), 'group page two');
  await evaluate(`const buttons = teamNode('list').querySelectorAll('button');
    buttons[0].click(); buttons[1].click();`);
  await until(() => evaluate(`teamNode('detail').querySelector('h3')?.textContent === '接口检查 22'`), 'latest team detail');
  await evaluate(`teamFixture.finishPreviousDetail()`);
  assert.ok(await evaluate(`teamNode('list').querySelector('[aria-current]').textContent.includes('顺序 22 · 2 次') &&
    teamNode('detail').textContent.includes('评审') && teamNode('detail').textContent.includes('echo ready') &&
    teamNode('detail').querySelector('h3').textContent === '接口检查 22'`));
  assert.deepEqual(await evaluate(`(() => {
    const {id, key, serial, connection_id} = teamFixture.queries.find(q => q.view === 'detail' && q.id === '22');
    return [id, key, serial, connection_id];
  })()`), ['22',boardKey,serial,connection]);

  await evaluate(`const form = teamNode('detail').querySelector('form');
    form.elements.namedItem('rounds').value = '2'; form.requestSubmit(); form.requestSubmit();`);
  await until(() => evaluate(`document.getElementById('board-tests-result').textContent.includes('任务 19')`), 'durable team task receipt');
  const starts = await evaluate(`teamFixture.starts.map(({key,serial,connection_id,kind,source,case:caseId,rounds,request_id}) =>
    ({key,serial,connection_id,kind,source,caseId,rounds,request_id}))`);
  assert.equal(starts.length,1);
  const {request_id, ...payload} = starts[0];
  assert.ok(request_id);
  assert.deepEqual(payload,{key:boardKey,serial,connection_id:connection,kind:'board-test',source:'titanx',caseId:22,rounds:2});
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
  await until(() => evaluate(`teamNode('detail').textContent.includes('第 3 轮失败') &&
    teamNode('detail').querySelector('button[type="submit"]')?.textContent.includes('复测')`), 'deep-linked retry');
  assert.ok(await evaluate(`teamNode('detail').querySelector('details').textContent
    .includes('第 3 轮 · 退出码 2 · original-command')`));
  assert.deepEqual(await evaluate(`(() => {
    const {plan_id,job_id,record_id,key,serial,connection_id} = teamFixture.queries.find(q => q.view === 'retry');
    return [plan_id,job_id,record_id,key,serial,connection_id];
  })()`), ['123','job_1','321',boardKey,serial,connection]);
  await evaluate(`(() => {
    const form = teamNode('detail').querySelector('form');
    form.elements.namedItem('rounds').value = '101'; form.requestSubmit();
    form.elements.namedItem('rounds').value = '3'; form.requestSubmit(); form.requestSubmit();
  })()`);
  await until(() => evaluate(`teamFixture.starts.length === 2`), 'verified retry submitted');
  const {request_id: retryRequest, client_id: retryClient, ...retry} = await evaluate('teamFixture.starts[1]');
  assert.ok(retryRequest && retryRequest !== request_id);
  assert.equal(retryClient, await evaluate('teamFixture.starts[0].client_id'));
  assert.deepEqual(retry, {key:boardKey, serial, connection_id:connection, kind:'board-test',
    source:'titanx', case:22, rounds:3, retry:{plan_id:'123',job_id:'job_1',record_id:'321'}});
  await evaluate(`document.getElementById('board-tests-close').click();
    history.replaceState(null, '', ${JSON.stringify('#device='+serial)});
    teamFixture.personal = true; teamFixture.catalogueFailure = true;`);
  await until(() => evaluate(`!document.getElementById('board-tests-dialog').open`), 'retry view closed');
  await evaluate(`document.getElementById('b-board-tests').click(); teamNode('tab').click();`);
  await until(() => evaluate(`teamNode('status').textContent.includes('用例列表读取失败') && Boolean(${logs})`),
    'local personal profile enables log lookup even if the catalogue fails');
  await evaluate(`window.logsPanel = ${logs}; logsPanel.open = true; logRequest('72');`);
  await until(() => evaluate(`logsPanel.textContent.includes('setup log') && teamNode('status').textContent.includes('用例列表读取失败')`),
    'manual log lookup independent of catalogue failure');
  await evaluate(`teamFixture.catalogueFailure = false; teamSearch('');`);
  await until(() => evaluate(`Boolean(teamNode('list').querySelector('button')) && !teamNode('group')`), 'personal catalogue');
  await evaluate(`teamNode('list').querySelector('button').click()`);
  await until(() => evaluate(`teamNode('detail').querySelector('form')?.checkVisibility()`), 'personal launch');
  await evaluate(`teamNode('detail').querySelector('form').requestSubmit()`);
  await until(() => evaluate(`document.getElementById('board-tests-plan-log')?.checkVisibility()`), 'receipt plan link in local run history');
  await evaluate(`teamFixture.catalogueFailure = true; document.getElementById('board-tests-plan-log').click()`);
  await until(() => evaluate(`document.querySelector('.tx-personal-logs[open]')?.textContent.includes('setup log') &&
    teamNode('status').textContent.includes('用例列表读取失败') &&
    teamFixture.queries.filter(q => q.view === 'personal-logs' && q.task_id === 'team-fixture' && q.plan_id === '19').length === 1`),
    'receipt link opens the original personal plan logs');
  return {personal_job_and_round_logs:true, personal_receipt_link:true, server_and_group_paging:true, stale_list_and_detail_ignored:true, exact_team_scope:true,
    acknowledged_launch_clears_request:true, next_launch_available:true, retry_submission:true};
};
