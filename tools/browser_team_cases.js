'use strict';
const assert = require('node:assert/strict');

module.exports = async function teamCases({evaluate, rpc, until, boardKey, serial, connection, scoped = false}) {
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
      if (url.pathname === '/api/board-test-cases')
        return scoped ? deny() : Promise.resolve(Response.json({cases:[{id:'rtc-wake', kind:'builtin', name:'内置休眠'}]}));
      if (url.pathname === '/api/tasks' && url.searchParams.get('limit') === '100')
        return Promise.resolve(Response.json({tasks:[]}));
      if (url.pathname === '/api/team-test-cases') {
        const params = Object.fromEntries(url.searchParams);
        fixture.queries.push(params);
        if (scoped && (!['cases','detail','round'].includes(params.view)
            || Object.entries(scope).some(([key,value]) => params[key] !== value))) return deny();
        if (params.view === 'groups') return Promise.resolve(Response.json({groups:[{id:3,name:'接口回归'}]}));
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
        const result = {configured:true,page:Number(params.page),page_size:2,total:4,cases:members.slice(0,2)};
        if (params.name === '第一次') return new Promise(resolve => {
          fixture.finishPreviousSearch = () => resolve(Response.json({...result,cases:[members[7]]}));
        });
        return Promise.resolve(Response.json(result));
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
    [true,true,true,'运行记录']);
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
  return {server_and_group_paging:true, stale_list_and_detail_ignored:true, exact_team_scope:true,
    acknowledged_launch_clears_request:true, next_launch_available:true, retry_submission:true};
};
