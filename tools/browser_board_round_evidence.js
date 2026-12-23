'use strict';
const assert = require('node:assert/strict');

module.exports = async function boardRoundEvidence({evaluate, until, boardKey, serial, connection, rpc, saveScreenshot}) {
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  const text = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ')?.textContent');
  const show = (selector, expected) => until(async () => (await text(selector))?.includes(expected), expected);
  const inPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const localId = 'a'.repeat(24), teamId = 'b'.repeat(24), missingId = 'c'.repeat(24);

  const partialId = 'd'.repeat(24), longId = 'e'.repeat(24);
  await inPage((localId, teamId, missingId, partialId, longId, serial, connection_id) => {
    const original = window.fetch;
    const fixture = window.boardRoundFixture = {requests:[], copied:null, teamReads:0};
    const execCopy = document.execCommand;
    const textarea = HTMLTextAreaElement.prototype;
    const property = Object.getOwnPropertyDescriptor(textarea, 'value');
    Object.defineProperty(textarea, 'value', {...property, set(value) {
      if (!this.isConnected) fixture.copyInput = value;
      property.set.call(this, value);
    }});
    fixture.restore = () => {
      window.fetch = original;
      document.execCommand = execCopy;
      Object.defineProperty(textarea, 'value', property);
    };
    document.execCommand = command => {
      fixture.copied = Array.from(document.querySelectorAll('textarea')).find(area => area.style.opacity === '0')?.value;
      return command === 'copy';
    };
    const local = {id:localId, kind:'board-test', state:'completed', result:{case_name:'Local fixture', completed_rounds:30,
      serial_artifact_id:'fixture-aggregate',report_artifact_id:'fixture-report',recent_rounds:[
        {round:29, status:'passed', serial_artifact_id:'fixture-one'},
        {round:30, status:'passed', serial_offset:24, serial_size:31, serial_lines:2, serial_incomplete:true,
          command_results:[{index:1,status:'passed',expected_matched:true}]},
      ]}};
    const team = {id:teamId, kind:'team-plan', state:'completed', result:{source:'titanx',case_name:'Team fixture',
      platform_device:'fixture-target',platform_task_id:19,completed_rounds:1,recent_rounds:[{round:1,status:'passed'}]}};
    const batch={...team,id:'1'.repeat(24),result:{source:'titanx',platform_device:'pc-example:1',platform_task_id:42,completed_rounds:2,total_rounds:2,
      cases:[1,2].map(n=>({target:'board',case_code:'GROUP_'+n,case_id:n,task_case_id:500+n,job_id:'42_1',
        state:'completed',completed_rounds:1,total_rounds:1,
        recent_rounds:[{round:1,job_id:'42_1',status:'passed',task_case_id:500+n}]}))}};
    const partial = {...team, id:partialId, state:'failed', progress:{total:30,done:20,phase:'team-test-incomplete'},
      error:'团队测试未通过，请核对平台作业状态和逐轮结果',
      result:{...team.result, personal:true, platform_task_id:20, completed_rounds:20,
        recent_rounds:Array.from({length:30}, (_, i) => ({round:i+1,
          status:i < 20 ? 'passed' : i < 22 ? 'failed' : 'uncertain', status_source:i < 20 ? 'round_log' : undefined}))}};
    const longRow = n => ({round:n,status:n <= 500 ? 'passed' : n === 501 ? 'failed' : 'uncertain',
      status_source:n <= 500 ? 'round_log' : undefined});
    const long = {...partial,id:longId,progress:{total:1000,done:500,phase:'team-test-incomplete'},
      result:{...partial.result,total_rounds:1000, completed_rounds:500, first_issue:longRow(501),
        recent_rounds:Array.from({length:20},(_,i) => longRow(981+i))}};
    const missing = {id:missingId, kind:'board-test', state:'completed', result:{case_name:'Expired fixture'}};
    for (const task of [local,team,partial,long,missing,batch]) {
      task.board_targets=[serial];task.targets=[{connection_id,serial}];
    }
    const raw = round => '\u001b[31mDECKLAB-CASE ' + localId + ' ' + round + ' raw ' + round + '\r\nsecond line\r\n';
    window.fetch = (resource, init) => {
      const url = new URL(resource, location.href), query = Object.fromEntries(url.searchParams);
      if (url.pathname === '/api/board-test-cases' && query.view === 'round') {
        fixture.requests.push({path:url.pathname, ...query});
        return Promise.resolve(Response.json({task_id:localId, serial:query.serial,
          round:{round:2,status:'passed'}, serial_artifact:{artifact_id:'fixture-aggregate',offset:5,size:11}}));
      }
      if (url.pathname === '/api/board-test-cases') return Promise.resolve(Response.json({cases:[]}));
      if (url.pathname === '/api/hardware' && query.test_cases) return Promise.resolve(Response.json({test_cases:['rtc-wake']}));
      if (url.pathname === '/api/tasks' && query.target_serial) return Promise.resolve(Response.json({tasks:[local, team, missing, partial, long, batch]}));
      if (url.pathname === '/api/task' && query.id === batch.id) return Promise.resolve(Response.json({task:batch}));
      if (url.pathname === '/api/task' && query.id === longId) return Promise.resolve(Response.json({task:long}));
      if (url.pathname === '/api/task' && query.id === partialId) return Promise.resolve(Response.json({task:partial}));
      if (url.pathname === '/api/task' && query.id === localId) return Promise.resolve(Response.json({task:local}));
      if (url.pathname === '/api/task' && query.id === missingId)
        return Promise.resolve(Response.json({error:'fixture execution no longer available'},{status:404}));
      if (url.pathname === '/api/task' && query.id === teamId) {
        if (fixture.finishTeamLookup) return Promise.resolve(Response.json({task:team}));
        return new Promise(resolve => {
          fixture.finishTeamLookup = () => resolve(Response.json({task:team}));
        });
      }
      if (url.pathname === '/api/artifact-download') {
        const range = new Headers(init?.headers).get('Range');
        fixture.requests.push({path:url.pathname, ...query, range});
        if (query.id === 'fixture-aggregate') return Promise.resolve(new Response(raw(range === 'bytes=24-54' ? 30 : 2),{status:206}));
        if (query.id === 'fixture-one') return new Promise(resolve => {
          fixture.localRead = {signal:init.signal, finish:() => resolve(new Response(raw(29)))};
        });
      }
      if (url.pathname === '/api/team-test-cases' && query.view === 'round') {
        fixture.requests.push({path:url.pathname,...query});
        if (query.task_id === batch.id) {
          const member=batch.result.cases[fixture.wrongCase?0:Number(query.task_case_id)-501];
          return Promise.resolve(Response.json({case_code:member.case_code,round:member.recent_rounds[0],commands:[],logs:[]}));
        }
        if (query.task_id === longId) {
          const n = Number(query.round);
          if (query.page_size) {
            const page = {task_id:longId, serial:query.serial, total_rounds:1000,
              rounds:Array.from({length:Number(query.page_size)}, (_,i) => longRow(n+i))};
            if (n === 41) page.rounds.pop();
            if (n === 81) return new Promise(resolve => {
              fixture.latePage = {signal:init.signal, finish:() => resolve(Response.json(page))};
            });
            return Promise.resolve(Response.json(page));
          }
          if (query.log_cursor) return Promise.resolve(Response.json({round:longRow(n),logs:['older output '+n]}));
          return Promise.resolve(Response.json({round:longRow(n),target:'pc',script_sha256:'a'.repeat(64),logs:['newer output '+n],
            commands:[{id:'script-'+n,round:n,kind:'serial-command',phase:'execute',command:'true',state:'completed'}],
            next_log_cursor:'9007199254740997'}));
        }
        if (query.task_id === partialId) return Promise.resolve(Response.json({
          round:partial.result.recent_rounds[Number(query.round)-1],
          commands:query.round === '21' ? [{id:'fixture-stage',round:21,kind:'serial-command',phase:'upload',
            command:'stage fixture',state:'failed',wait_rx_bytes:9}] : [],logs:[]}));
        if (++fixture.teamReads === 1) return Promise.resolve(Response.json({error:'fixture first read failed'},{status:503}));
        return Promise.resolve(Response.json({
          round:{round:1,started_at:'2026-09-21 10:00:00',ended_at:'2026-09-21 10:00:04'},
          commands:[{id:'fixture-network',scope:'reservation',kind:'ssh-command',phase:'network',exit_code:0,
            command_redacted:true,output_redacted:true,command:'unused command',stdout:'unused output',stderr:'unused error'},
            {id:'fixture-receipt',round:1,kind:'ssh-command',phase:'execute',
            exit_code:0,command:'true',stdout:'fixture stdout',stderr:'fixture stderr',identity_channel:'uart',login_source:'profile'}],
          script:{stdin_size:18, script_preview:'printf fixture',stdin_sha256:'a'.repeat(64)},
          script_url:'https://example.test/team/plan.sh',
          serial:{data:'fixture parallel UART',limited:true},
          logs:['fixture platform report']
        }));
      }
      return original(resource, init);
    };
  }, localId, teamId, missingId, partialId, longId, serial, connection);
  const selectRun = id => inPage(id => {
    const history = document.querySelector('#board-tests-history');
    history.value = id;
    history.dispatchEvent(new Event('change',{bubbles:true}));
  }, id);

  try {
    await click('#grid > .dev[data-key=' + JSON.stringify(boardKey) + ']');
    await click('#b-board-tests');
    await until(() => evaluate("!!document.querySelector('#board-tests-show-runs:enabled')"), 'run history ready');
    if (await evaluate("document.querySelector('#board-tests-show-runs').getAttribute('aria-pressed') !== 'true'"))
      await click('#board-tests-show-runs');
    await until(() => evaluate("document.querySelector('#case-record-detail button.pri')?.checkVisibility()"), 'record summary independent of board status');
    await click('#case-record-detail button.pri');
    await until(() => evaluate("document.querySelector('#board-tests-history')?.checkVisibility()"), 'visible run history');
    await show('#board-tests-log','raw 30');
    assert.equal(await text('#board-tests-log'),'raw 30\nsecond line\n');
    assert.match(await text('#board-tests-log-note'), /2 行.*串口记录有缺口/);
    assert.match(await text('#board-tests-command-results'), /命令 1.*匹配串口/);
    assert.deepEqual(await inPage(() => {
      const request = boardRoundFixture.requests[0];
      const download = document.querySelector('#board-tests-log-download');
      return [request.key, request.serial, request.range, new URL(download.href).searchParams.get('id'), download.textContent];
    }), [boardKey, serial, 'bytes=24-54', 'fixture-aggregate', '下载本次串口']);
    await click('#board-tests-copy');
    assert.equal(await evaluate('boardRoundFixture.copyInput'), '\u001b[31mDECKLAB-CASE ' + localId + ' 30 raw 30\r\nsecond line\r\n');
    assert.match(await evaluate('boardRoundFixture.copied'), /DECKLAB-CASE.*raw 30\nsecond line/);

    await inPage(() => {
      document.querySelector('#board-tests-round-number').value = '2';
      document.querySelector('#board-tests-jump').requestSubmit();
    });
    await show('#board-tests-log-title','第 2 轮');
    await show('#board-tests-log','raw 2');
    assert.deepEqual(await inPage(() => boardRoundFixture.requests.filter(request => request.id).map(request => [request.id, request.range])),
      [['fixture-aggregate','bytes=24-54'],['fixture-aggregate','bytes=5-15']]);
    const older = await evaluate("boardRoundFixture.requests.find(row => row.path === '/api/board-test-cases')");
    assert.deepEqual(older, {path:'/api/board-test-cases', key:boardKey, serial, connection_id:connection,
      view:'round', task_id:localId, round:'2'});

    await click('#board-tests-rounds button[data-round="29"]');
    await until(() => evaluate('!!boardRoundFixture.localRead'), 'held independent round artifact');
    assert.equal(await text('#board-tests-log-download'),'下载本轮串口');
    assert.equal(await inPage(() => boardRoundFixture.requests.at(-1).range), null);
    await selectRun(teamId);
    await until(() => evaluate('!!boardRoundFixture.finishTeamLookup'), 'waiting on new historical run');
    assert.equal(await text('#board-tests-result'), '', 'the previous run summary clears before the new lookup returns');
    assert.equal(await evaluate("document.querySelector('#board-tests-jump').hidden"), true,
      'the old run cannot be queried through the new selection');
    assert.equal(await evaluate('boardRoundFixture.localRead.signal.aborted'), true, 'changing runs retires the previous evidence request immediately');
    await evaluate('boardRoundFixture.localRead.finish()');
    assert.equal(await evaluate("document.querySelector('#board-tests-log').hidden && !document.querySelector('#board-tests-log').textContent.includes('raw 29')"), true);
    await evaluate('boardRoundFixture.finishTeamLookup()');
    await show('#board-tests-log-note','fixture first read failed');
    assert.match(await text('#board-tests-log-title'), /第 1 轮执行详情/);
    await click('#board-tests-command-results button');
    await show('#board-tests-log-note','本轮命令通道 · SSH');
    const details = await text('#board-tests-command-results');
    for (const marker of ['执行脚本','退出码 0','fixture-receipt','fixture stdout','fixture stderr','fixture parallel UART',
      'fixture platform report','printf fixture','板号核对通道 · UART 串口','SSH 登录来源 · DeckLab 默认配置',
      '串口归档预览已截断','网络准备与检查','已隐藏含无线凭据的命令','已隐藏可能含无线凭据的输出']) assert.match(details, new RegExp(marker));
    assert.doesNotMatch(details, /unused (command|output|error)/);
    const links = await inPage(() => {
      const link = document.querySelector('#board-tests-command-results a');
      return [link.href, link.target, link.rel];
    });
    assert.deepEqual(links,['https://example.test/team/plan.sh','_blank','noopener noreferrer']);
    assert.deepEqual(await inPage(() => boardRoundFixture.requests.filter(request => request.path === '/api/team-test-cases')
      .map(request => [request.key,request.serial,request.connection_id,request.task_id,request.round])),
      Array.from({length:2}, () => [boardKey,serial,connection,teamId,'1']));
    assert.equal(await evaluate("document.querySelector('#board-tests-rounds button[data-round=\"1\"]').getAttribute('aria-pressed')"), 'true');
    await selectRun(missingId);
    await show('#board-tests-log-note','fixture execution no longer available');
    assert.equal(await text('#board-tests-command-results'),'');
    await selectRun(teamId);
    await show('#board-tests-command-results','fixture stdout');
    await selectRun(partialId);
    await show('#board-tests-result','通过 20 轮 / 30');
    assert.match(await text('#board-tests-result'), /团队测试未通过/);
    await show('#board-tests-log-title','第 21 轮');
    await show('#board-tests-command-results','超时前收到 9 字节');
    assert.match(await text('#board-tests-command-results'), /未收到完整退出回执/);
    assert.doesNotMatch(await text('#board-tests-command-results'), /检查主机串口和 USB 连接/);
    assert.deepEqual(await inPage(() => ['passed','failed','uncertain'].map(state =>
      document.querySelectorAll('#board-tests-rounds [data-state="'+state+'"]').length)), [20,2,8]);
    await click('#board-tests-rounds button[data-round="20"]');
    await show('#board-tests-log-note','已核对 TitanX 本轮日志');
    assert.deepEqual(await inPage(id => boardRoundFixture.requests.filter(r => r.task_id === id).map(r => r.round),
      partialId), ['21','20']);
    await selectRun(longId);
    await show('#board-tests-result','通过 500 轮 / 1000');
    await show('#board-tests-command-results','newer output 501');
    assert.match(await text('#board-tests-result'), /第 501 轮 · 失败/);
    assert.match(await text('#board-tests-result'), /团队测试未通过/);
    assert.doesNotMatch(await text('#board-tests-result'), /undefined/);
    const pager = '#board-tests-rounds .team-round-pages';
    const jump = n => inPage(n => {
      const form = document.querySelector('#board-tests-rounds .team-round-pages form');
      form.elements.namedItem('round').value = String(n);
      form.requestSubmit();
    },n);
    await show(pager,'981–1000');
    await jump(500);
    await show(pager,'481–500');
    await show('#board-tests-command-results','newer output 500');
    await show('#board-tests-log-note','已核对 TitanX 本轮日志');
    if (saveScreenshot) {
      await evaluate("document.querySelector('.team-round-pages').scrollIntoView({block:'center'})");
      await saveScreenshot('team-plan-round-500.png');
    }
    await click('#board-tests-command-results .team-log-pages button:last-of-type');
    await show('#board-tests-command-results','older output 500');
    assert.match(await text('#board-tests-command-results'), /script-500/);
    assert.doesNotMatch(await text('#board-tests-command-results'), /newer output/);
    await click('#board-tests-command-results .team-log-pages button:first-of-type');
    await show('#board-tests-command-results','newer output 500');
    await click(pager+' div button:last-of-type');
    await show('#board-tests-command-results','newer output 501');
    await click(pager+' div button:first-of-type');
    await show('#board-tests-command-results','newer output 500');
    await jump(1000);
    await show('#board-tests-command-results','newer output 1000');
    await jump(1);
    await show('#board-tests-command-results','newer output 1');
    assert.ok(await inPage(() => {
      const list = document.querySelector('#board-tests-rounds');
      return list.querySelector('button[aria-pressed="true"]').getBoundingClientRect().bottom <= list.getBoundingClientRect().bottom+1;
    }), 'jump brings the selected row into view');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await evaluate("document.querySelector('.team-round-pages').scrollIntoView({block:'center'})");
    if (saveScreenshot) await saveScreenshot('team-plan-round-mobile.png');
    assert.ok(await inPage(() => {
      const list = document.querySelector('#board-tests-rounds'), bar = list.querySelector('.team-round-pages');
      return bar.scrollWidth <= list.clientWidth && list.clientHeight - bar.offsetHeight >= 66;
    }), 'round controls leave space for the list on a phone');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await jump(41);
    await show(pager,'回执与所选轮次不匹配');
    assert.match(await text('#board-tests-command-results'), /newer output 1/);
    const requests = await inPage(id => boardRoundFixture.requests.filter(r => r.task_id === id),longId);
    assert.ok(requests.every(r => r.key === boardKey && r.serial === serial && r.connection_id === connection));
    assert.ok(requests.some(r => r.round === '481' && r.page_size === '20'));
    assert.ok(requests.some(r => r.round === '500' && r.log_cursor === '9007199254740997'));
    await jump(81);
    await until(() => evaluate('!!boardRoundFixture.latePage'), 'pending round page');
    await selectRun(partialId);
    await show('#board-tests-log-title','第 21 轮');
    assert.equal(await evaluate('boardRoundFixture.latePage.finish(); boardRoundFixture.latePage.signal.aborted'),true);
    await show('#board-tests-command-results','超时前收到 9 字节');
    assert.equal(await text(pager),undefined);
    await selectRun('1'.repeat(24));
    await show('#board-tests-log-note','GROUP_1');
    await evaluate('boardRoundFixture.wrongCase=true');
    await click('#board-tests-rounds li:nth-child(2) button');
    await show('#board-tests-log-note','回执与所选轮次不匹配');
    await evaluate('boardRoundFixture.wrongCase=false');
    await click('#board-tests-rounds li:nth-child(1) button');
    await show('#board-tests-log-note','GROUP_1');
    await click('#board-tests-rounds li:nth-child(2) button');
    await show('#board-tests-log-note','GROUP_2');
    await show('#board-tests-result','板端 · Shell');
    assert.doesNotMatch(await text('#board-tests-result'),/undefined/);
    assert.deepEqual(await inPage(()=>boardRoundFixture.requests.filter(r=>r.task_id==='1'.repeat(24)).map(
      r=>[r.task_case_id,r.round])),[['501','1'],['502','1'],['501','1'],['502','1']]);
    if (saveScreenshot) await saveScreenshot('case-batch-round.png');
    await click('#board-tests-close');
    await until(() => evaluate("!document.querySelector('#board-tests-dialog').open"), 'close use case library');
    await click('#b-tasks');
    await until(() => inPage(() => [...document.querySelectorAll('#d-tasks button')].some(button => button.textContent === '查看轮次')), 'background task evidence link');
    await inPage(() => [...document.querySelectorAll('#d-tasks button')].find(button => button.textContent === '查看轮次').click());
    await show('#board-tests-log','raw 30');
    return {localRange:true, independentArtifact:true, rawCopy:true, olderRoundThroughStation:true, staleRunResponseIgnored:true,
      teamReceiptsAndChannels:true, partialTeamRounds:true, longPlanPages:true, logCursor:true, stalePageCancelled:true, safeScriptLink:true, teamRetry:true, expiredRunRecovery:true, taskDrawerEntry:true};
  } catch (error) {
    const state = await inPage(() => ({
      status:document.querySelector('#board-tests-status')?.textContent,
      note:document.querySelector('#board-tests-log-note')?.textContent,
      requests:boardRoundFixture.requests,
    }));
    throw new Error(error.message + ' ' + JSON.stringify(state), {cause:error});
  } finally {
    await evaluate('boardRoundFixture.restore()');
  }
};
