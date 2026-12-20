'use strict';
const assert = require('node:assert/strict');

module.exports = async function localCaseLaunch({evaluate, rpc, until, boardKey, serial, connection}) {
  const customId = 'shell-' + 'a'.repeat(24);
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    const builtin = {id:'rtc-wake',kind:'builtin',name:'内置休眠', description:'测试 RTC 唤醒'};
    const custom = {id:${JSON.stringify(customId)},kind:'shell',name:'两条 Shell 命令',revision:7,
      commands:[{command:'echo ready',expected:'ready'},{command:'true'}]};
    const completed = (id, name) => ({id,kind:'board-test',state:'completed',result:{case_name:name}});
    const previous = completed('previous-run','较新的旧任务');
    const older = completed('older-run','更早的旧任务');
    const fixture = window.localCaseFixture = {starts:[], requests:[], cancellations:[], lookups:[], artifacts:[], confirmations:[]};
    window.confirm = message => { fixture.confirmations.push(message); return true; };
    const active = () => ({id:'new-run',kind:'board-test',state:fixture.cancelled ? 'cancelled' : 'running',
      ...(fixture.recovery ? {flash:{recovery_required:true, attempt_id:'original-attempt'}} : {}),
      progress:{total:30},result:{case:custom.id,case_name:custom.name,completed_rounds:27,
        ...(fixture.cancelled ? {} : {in_flight:28,current_command:2,total_commands:2}),
        report_artifact_id:'fixture-report',serial_artifact_id:'fixture-serial',
        recent_rounds:[{round:27,status:'passed',reason:'本轮通过'}]}});
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (url.pathname === '/api/hardware' && url.searchParams.has('test_cases')) {
        return Promise.resolve(Response.json({test_cases:[builtin.id],test_case_connection:{usb_port:'2-3.1',uart:'ttyS0'}}));
      }
      if (url.pathname === '/api/board-test-cases') {
        if (url.searchParams.get('view') === 'round') {
          const query = Object.fromEntries(url.searchParams);
          fixture.lookups.push(query);
          return Promise.resolve(Response.json({task_id:'new-run', serial:query.serial,
            round:{round:5,status:'passed',reason:'较早样本',
              command_results:[{index:1,status:'passed',expected_matched:true}]},
            serial_artifact:{artifact_id:'fixture-serial',offset:12,size:10}}));
        }
        return Promise.resolve(Response.json({cases:[builtin,custom]}));
      }
      if (url.pathname === '/api/tasks' && url.searchParams.get('history') === 'cases' && url.searchParams.get('summary') === '1') {
        return Promise.resolve(Response.json({tasks:[previous,older]}));
      }
      if (url.pathname === '/api/task-start') {
        fixture.starts.push(JSON.parse(options.body));
        return Promise.resolve(Response.json({error:'模拟提交响应丢失'}, {status:503}));
      }
      if (url.pathname === '/api/task') {
        const {id,request_id,key,serial} = Object.fromEntries(url.searchParams);
        fixture.requests.push({id,request_id,key,serial});
        if (request_id && request_id === fixture.starts[0]?.request_id) {
          return new Promise(resolve => { fixture.resolveLookup = () => resolve(Response.json({task:active()})); });
        }
        if (id === 'new-run' || id === previous.id || id === older.id)
          return Promise.resolve(Response.json({task:id === 'new-run' ? active() : id === previous.id ? previous : older}));
      }
      if (url.pathname === '/api/task-cancel') {
        fixture.cancellations.push(JSON.parse(options.body));
        return new Promise(resolve => { fixture.resolveCancel = () => {
          fixture.cancelled = true;
          resolve(Response.json({task:active()}));
        }; });
      }
      if (url.pathname === '/api/artifact-download') {
        const {id,key,serial} = Object.fromEntries(url.searchParams);
        const range = new Headers(options?.headers).get('range');
        fixture.artifacts.push({id,key,serial,range});
        if (id === 'fixture-serial') return Promise.resolve(new Response('ready log\\n',{status:206}));
      }
      return fetch(input, options);
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.caseNode = name => document.getElementById('board-tests-' + name);
    window.chooseCaseField = (field, value) => {
      const element = caseNode(field);
      element.value = value;
      element.dispatchEvent(new Event('change', {bubbles:true}));
    };
    document.querySelector(${JSON.stringify(board)}).click(); document.getElementById('b-board-tests').click();`);
  await until(() => evaluate(`caseNode('history')?.textContent.includes('较新的旧任务') && !caseNode('run').disabled && caseNode('run').checkVisibility()`), 'ready local case');
  assert.equal(await evaluate(`caseNode('case').value`), 'rtc-wake');
  await evaluate(`chooseCaseField('case', ${JSON.stringify(customId)});
    chooseCaseField('unit','minutes'); caseNode('count').value = '2';
    caseNode('count').dispatchEvent(new InputEvent('input',{bubbles:true}));
    window.originalCount = caseNode('count');
    caseNode('run').click(); caseNode('run').click();`);
  await until(() => evaluate(`caseNode('status').textContent.includes('请查询原任务') && !caseNode('lookup').disabled`), 'unknown submission preserves lookup');
  const launches = await evaluate(`localCaseFixture.starts.map(({key,serial,connection_id,kind,case:caseId,
    case_revision,rounds,seconds,request_id}) => ({key,serial,connection_id,kind,caseId,case_revision,rounds,seconds,request_id}))`);
  assert.equal(launches.length, 1);
  const {request_id, ...launch} = launches[0];
  assert.ok(request_id);
  assert.deepEqual(launch,{key:boardKey,serial,connection_id:connection,kind:'board-test',caseId:customId,case_revision:7,seconds:120});
  assert.match(await evaluate('localCaseFixture.confirmations[0]'), /以 root 执行 Shell 脚本/);

  await evaluate(`chooseCaseField('history','older-run');`);
  await until(() => evaluate(`caseNode('result').textContent.includes('更早的旧任务')`), 'browse older run');
  assert.deepEqual(await evaluate(`[caseNode('run').disabled,caseNode('lookup').hidden,
    caseNode('count') === originalCount, caseNode('count').value, caseNode('unit').value,
    sessionStorage.getItem(${JSON.stringify('decklab-board-test:' + serial)})]`), [true,false,true,'2','minutes',request_id]);
  await evaluate(`caseNode('lookup').click(); caseNode('lookup').click();`);
  assert.equal(await evaluate(`localCaseFixture.requests.filter(r=>r.request_id).length`), 1);
  assert.deepEqual(await evaluate(`localCaseFixture.requests.find(r=>r.request_id)`),
    {request_id,key:boardKey,serial});
  await evaluate(`localCaseFixture.resolveLookup()`);
  await until(() => evaluate(`caseNode('result').textContent.includes('命令 2 / 2') && !caseNode('cancel').hidden`), 'lookup resumes original live run');
  assert.equal(await evaluate(`sessionStorage.getItem(${JSON.stringify('decklab-board-test:' + serial)})`), null);

  await evaluate(`caseNode('cancel').click(); caseNode('cancel').click();`);
  assert.equal(await evaluate(`localCaseFixture.cancellations.length`), 1);
  assert.deepEqual(await evaluate(`(() => {
    const {id,key,serial,connection_id} = localCaseFixture.cancellations[0];
    return [id,key,serial,connection_id];
  })()`), ['new-run',boardKey,serial,connection]);
  await evaluate(`chooseCaseField('history','older-run');`);
  await until(() => evaluate(`caseNode('result').textContent.includes('更早的旧任务')`), 'browse history while cancellation is pending');
  assert.equal(await evaluate("caseNode('cancel').hidden && caseNode('run').disabled"), true);
  await evaluate(`localCaseFixture.recovery = true; localCaseFixture.resolveCancel()`);
  await until(() => evaluate(`caseNode('history').querySelector('[value="new-run"]').textContent.includes('待核实')`),
    'observe the original run recovery hold in the background');
  assert.equal(await evaluate("caseNode('history').value === 'older-run' && caseNode('run').disabled && caseNode('release').hidden"), true);
  await evaluate('localCaseFixture.recovery = false');
  await until(() => evaluate(`!caseNode('run').disabled && caseNode('history').value === 'older-run' &&
    caseNode('result').textContent.includes('更早的旧任务')`), 'observe the released hold without changing the selected history');
  await evaluate(`chooseCaseField('history','new-run');`);
  await until(() => evaluate(`caseNode('cancel').hidden && caseNode('result').textContent.includes('已取消') &&
    caseNode('history').value === 'new-run'`), 'cancellation and selected run stay visible');
  await evaluate(`caseNode('round-number').value = '5'; caseNode('jump').requestSubmit();`);
  await until(() => evaluate(`caseNode('log').textContent.includes('ready log') &&
    caseNode('command-results').textContent.includes('匹配串口')`), 'earlier round serial receipt');
  assert.deepEqual(await evaluate('localCaseFixture.lookups'), [
    {view:'round',task_id:'new-run',round:'5',key:boardKey,serial,connection_id:connection},
  ]);
  assert.deepEqual(await evaluate('localCaseFixture.artifacts'), [
    {id:'fixture-serial',key:boardKey,serial,range:'bytes=12-21'},
  ]);
  return {scoped_shell_launch:true, unknown_request_survives_history:true, lookup_deduplicated:true,
    cancellation_deduplicated:true, background_run_and_recovery_hold:true,
    previous_round_wire_receipt:true, stable_form_draft:true};
};
