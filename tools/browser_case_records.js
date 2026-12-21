'use strict';

const assert = require('node:assert/strict');

// A plan created outside DeckLab has no local launch task. Also exercise the
// other direction: a local run must remain readable with TitanX unavailable.
module.exports = async function caseRecords({evaluate, rpc, until, boardKey, serial, connection, saveScreenshot}) {
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  const show = (selector, text) => until(() => evaluate('document.querySelector(' + JSON.stringify(selector) +
    ')?.textContent.includes(' + JSON.stringify(text) + ')'), text);
  const run = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const scope = {key:boardKey, serial, connection_id:connection};
  const mock = board => {
    const fetch = window.fetch.bind(window);
    const f = window.recordFixture = {queries:[], writes:[], read:[]};
    const item = {id:'91', code:'OS_BOOT_001', name:'软件重启后核对启动标识', times:500, started:74, state:'运行中'};
    const second = {id:'92', code:'USB_002', name:'检查 USB 存储设备', times:1, started:1, state:'执行成功'};
    const jobs = [
      {job_id:'jobA', serial:board.serial, state:'运行中',cases:[item]},
      {job_id:'jobB', serial:'DEMO-001', state:'已完成', cases:[second]},
    ];
    const plan = (id, name, jobs) => ({plan_id:id, name, project:'Demo', plan_url:'https://example.test/task/taskdetail?id=' + id,
      started:'2026-01-11 10:20:00', state:'已完成', jobs});
    const local = {id:'a'.repeat(24),kind:'board-test',state:'completed',created:1768075000,targets:[board],board_targets:[board.serial],
      result:{case_name:'读取系统版本',completed_rounds:1,total_rounds:1}};
    const team = {...local,id:'b'.repeat(24),kind:'team-plan',state:'failed',plan_url:plan('71').plan_url,
      result:{personal:true,source:'titanx',target:'pc',platform_task_id:71,case_name:'休眠与唤醒',total_rounds:1000,completed_rounds:100}};
    const port = {id:'c'.repeat(24),kind:'serial-command',state:'completed',created:1768085400,
      targets:[{serial:'',connection_id:'fixture-port'}],result:{serial_receipt:{local_case:{name:'查看接口状态',id:'example',revision:1}}}};
    const json = (v, status=200) => Promise.resolve(Response.json(v,{status}));
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      const path = url.pathname, query = Object.fromEntries(url.searchParams);
      if (/^\/api\/(task-start|task-cancel|task-release)$/.test(path)) {
        f.writes.push(path);
        return json({error:'unexpected mutation'},403);
      }
      if (path === '/api/team-test-cases') {
        f.queries.push(query);
        if (query.view === 'plans') {
          if (f.down) return json({error:'计划列表暂不可用'},502);
          const boardJobs = query.key && !f.badScope ? jobs.slice(0,1) : jobs;
          const active = {...plan('72','系统启动与外设回归',boardJobs),running:true,state:'运行中'};
          const failed = {...plan('71','休眠与唤醒',[{...jobs[0],state:'失败',cases:[
            {...item,name:'休眠与唤醒',code:'PM_010',state:'执行失败',started:101,times:1000,failed:[101]}]}]),passed:false};
          const older = {...plan('70','图形桌面登录',[{...jobs[0],state:'已完成',cases:[
            {...second,name:'进入桌面',code:'UI_022'}]}]),passed:true};
          const plans = query.plan_id ? [active,failed,older].filter(p => p.plan_id===query.plan_id)
            : query.status ? [active] : query.page==='2' ? [older] : [active,failed];
          const result = {configured:true, personal:!f.legacy, mapped:true, plans, has_more:query.page==='1' && !query.status};
          if (f.hold) {
            f.hold = false;
            return new Promise(resolve => { f.resume = () => resolve(json({...result,plans:[{...active,name:'旧范围结果'}]})); });
          }
          return json(result);
        }
        if (query.view === 'personal-logs') {
          const job = jobs.find(j => j.job_id===query.job_id);
          if (!job || job.serial!==query.serial) return json({error:'wrong job'},409);
          const round = Number(query.round);
          return json({plan_id:query.plan_id, job_id:job.job_id, state:job.state, cases:job.cases.map(c=>({...c,times:1000})),
            serial_receipts:[{id:'e'.repeat(24),round,exit_code:0,state:'completed'}],
            adb_receipts:[{id:'f'.repeat(24),round:round+1,state:'failed'}],logs:['第 ' + round + ' 轮 · 读取启动标识']});
        }
        return json({configured:true,personal:true,cases:[],page:1,total:0,page_size:20});
      }
      if (path === '/api/tasks' && query.history === 'cases') {
        f.read.push(query);
        return json({tasks:query.target_serial ? [local,team] : [local,team,port]});
      }
      if (path === '/api/task' && query.id) {
        f.last = query;
        const task = [local,team,port].find(t => t.id===query.id);
        return task ? json({task}) : json({error:'未找到原命令'},404);
      }
      return fetch(input,options);
    };
  };
  const snapshot = async name => {
    assert.equal(await evaluate(`['#board-tests-dialog','#case-record-list','#case-record-work']
      .every(s=>{const el=document.querySelector(s);return el.scrollWidth<=el.clientWidth+1})`),true,name + ' layout');
    if (saveScreenshot) await saveScreenshot('case-' + name + '.png');
  };
  await run(mock,scope);
  await click('#b-station-cases');
  await until(() => evaluate("document.querySelector('#board-tests-batch-tab')?.checkVisibility()"), 'history available before dispatch');
  await click('#board-tests-batch-tab');
  await show('#case-record-detail','检查 USB 存储设备');
  await show('#case-record-list','查看接口状态');
  assert.equal(await evaluate("document.querySelectorAll('#case-record-list li').length"),4,'matching local and remote records join');
  assert.equal(await evaluate("document.querySelectorAll('#case-record-detail .case-job').length"),2);
  assert.equal(await evaluate("document.querySelector('#case-record-detail a').href"),'https://example.test/task/taskdetail?id=72');
  assert.ok(await evaluate("document.querySelector('#case-record-detail').textContent.includes('已开始 74 / 500 轮')"));
  assert.ok(!await evaluate("document.querySelector('#case-record-detail').textContent.includes('通过 74')"));
  await snapshot('station-records');
  await click('#case-record-list .case-record-actions button');
  await show('#case-record-list','图形桌面登录');
  await click('#case-record-list li:nth-child(2) button');
  await show('#case-record-detail','失败 1 轮');
  await click('#case-record-detail .case-assignment-actions button:nth-child(2)');
  await show('#case-record-logs','第 101 轮 · 读取启动标识');
  assert.ok(await evaluate("document.querySelector('#case-record-logs').textContent.includes('本轮命令通路 · 串口')"));
  assert.ok(!await evaluate("document.querySelector('#case-record-logs').textContent.includes('本轮命令通路 · ADB')"));
  await click('#case-record-logs details details button');
  await show('#case-record-detail','未找到原命令');
  assert.deepEqual(await evaluate("recordFixture.last"),{id:'e'.repeat(24),key:boardKey,serial});
  await run(() => { recordFixture.hold=true; document.querySelector('#case-record-refresh').click(); });
  await until(() => evaluate('!!recordFixture.resume'),'delayed station response');
  await click('#board-tests-close');
  await click('#grid > .dev[data-key=' + JSON.stringify(boardKey) + ']');
  await click('#b-board-tests');
  await click('#board-tests-show-runs');
  await show('#case-record-detail','软件重启后核对启动标识');
  await evaluate('recordFixture.resume();new Promise(requestAnimationFrame)');
  assert.deepEqual(await evaluate("recordFixture.queries.filter(q=>q.view==='plans').at(-1)"),{view:'plans',page:'1',...scope});
  assert.equal(await evaluate("recordFixture.read.at(-1).target_serial"),serial);
  assert.equal(await evaluate("document.querySelectorAll('#case-record-detail .case-job').length"),1);
  assert.ok(!await evaluate("/旧范围结果|检查 USB 存储设备|查看接口状态/.test(document.querySelector('#case-records').textContent)"));
  await click('#case-record-detail .case-assignment-actions button');
  await show('#case-record-logs','第 74 轮 · 读取启动标识');
  assert.deepEqual(await evaluate("recordFixture.queries.at(-1)"),
    {...scope,view:'personal-logs',plan_id:'72',job_id:'jobA',task_case_id:'91',round:'74'});
  await snapshot('board-records');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:false});
  await snapshot('board-mobile');
  await run(() => {
    const field = document.querySelector('.case-record-search input');
    field.value='70';
    field.dispatchEvent(new InputEvent('input',{bubbles:true}));
    field.form.requestSubmit();
  });
  await show('#case-record-detail','进入桌面');
  assert.equal(await evaluate("document.querySelectorAll('#case-record-list li').length"),1);
  await run(() => {
    const sel = document.querySelector('#case-record-list select');
    sel.value='running'; sel.dispatchEvent(new Event('change',{bubbles:true}));
  });
  await show('#case-record-detail','软件重启后核对启动标识');
  assert.equal(await evaluate("recordFixture.queries.at(-1).status"),'running');
  await evaluate("recordFixture.badScope=true;document.querySelector('#case-record-refresh').click()");
  await show('#case-record-list','范围不符');
  await evaluate("recordFixture.badScope=false;recordFixture.legacy=true;document.querySelector('#case-record-list select').value='all';" +
    "document.querySelector('#case-record-list select').dispatchEvent(new Event('change',{bubbles:true}))");
  await show('#case-record-list','更新工位服务');
  await show('#case-record-list','休眠与唤醒');
  assert.equal(await evaluate("document.querySelector('#case-record-list').textContent.includes('系统启动与外设回归')"),false,
    'incompatible remote plans are hidden while local task receipts remain visible');
  await evaluate("recordFixture.down=true;document.querySelector('#case-record-refresh').click()");
  await show('#case-record-list','计划列表暂不可用');
  await show('#case-record-list','读取系统版本');
  await click('#case-record-list li:first-child button');
  await click('#case-record-detail button.pri');
  await show('#board-tests-result','读取系统版本');
  assert.equal(await evaluate('recordFixture.writes.length'),0);
  return {stationAndSingle:true, directPlatformPlans:true, scopedLogs:true, mergedReceipts:true, staleGuard:true, offline:true};
};
