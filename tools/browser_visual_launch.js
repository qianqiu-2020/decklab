'use strict';
const assert = require('node:assert/strict');

// The browser exercises the normal station shell. Only the visual API is substituted.
module.exports = async function visualLaunch({evaluate, rpc, until, boardKey, serial, connection}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    localStorage.setItem('decklab-language', 'zh-CN');
    const fetch = window.fetch.bind(window);
    const desktop = {id:'SCREEN', title:'检查桌面', session:'desktop', steps:'检查桌面状态', assertion:'桌面正常'};
    const camera = {id:'CAMERA', title:'检查摄像头', session:'desktop', camera_test_card:true};
    const login = {id:'LOGIN', title:'测试登录', session:'login', login_action:'sign-in', assertion:'已建立会话'};
    const custom = {id:'CUSTOM', title:'自定义用例', session:'desktop', custom:true};
    const archive = {run_id:'archived-visual', state:'completed', cases:[desktop],
      results:[{id:desktop.id, verdict:'PASS', answer:'历史检查结果', turn_id:'stored-turn'}], lease_released:true};
    const initialAccount = {username:'', password_saved:false, allow_mcp:false};
    let account = initialAccount;
    let launched;
    window.visualFixture = {writes:[], reads:[], failSave:true, complete:false, needsPassword:true};
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      const method = options?.method || 'GET';
      const state = window.visualFixture;
      if (url.pathname === '/api/visual-case-catalog') {
        return Promise.resolve(state.needsPassword ? Response.json({error:'远程运行图形用例前，请先设置并应用主访问密码。',
          code:'owner-password-required'}, {status:403}) :
          Response.json({revision:'visual-fixture', test_user:state.testUser, cases:[desktop,camera,login,custom], can_edit:!state.maintenance}));
      }
      if (url.pathname === '/api/visual-login-account') {
        if (method === 'GET') {
          state.reads.push(Object.fromEntries(url.searchParams));
          if (state.delayRead) return new Promise(resolve => {
            state.replyRead = () => resolve(Response.json(account));
          });
          if (state.failRead) return Promise.resolve(Response.json({error:'账号暂时不可用'}, {status:503}));
          if (state.testUser && !state.legacyResponse) return Promise.resolve(Response.json({
            username:state.testUser, source:'titanx', can_start_login:true, password_saved:true, allow_mcp:true,
            revision:'b'.repeat(64), can_edit:true
          }));
          return Promise.resolve(Response.json(state.maintenance
            ? {password_saved:true, allow_mcp:state.allowLogin, can_edit:false} : account));
        }
        const body = JSON.parse(options.body);
        state.writes.push({path:url.pathname, body});
        return new Promise(resolve => { state.replyAccount = () => {
          if (state.failSave && body.action === 'save') {
            state.failSave = false;
            resolve(Response.json({error:'模拟保存失败'}, {status:409}));
            return;
          }
          account = body.action === 'remove' ? initialAccount :
            {username:body.username, password_saved:true, allow_mcp:body.allow_mcp, revision:'a'.repeat(64)};
          resolve(Response.json(account));
        }; });
      }
      if (url.pathname === '/api/visual-case-replay' && state.maintenance) {
        state.liveReplay = Object.fromEntries(url.searchParams);
        return Promise.resolve(Response.json({run_state:'running', frames:{}, steps:[
          {tool:'click_desktop', phase:'tool-end', step:1, ok:true, id:'fixture-click', input:{x:20,y:10}},
        ]}));
      }
      if (url.pathname === '/api/visual-case-run') {
        if (method === 'POST') {
          const body = JSON.parse(options.body);
          state.writes.push({path:url.pathname, body});
          if (state.stale) return Promise.resolve(Response.json({error:'账号版本已变化'}, {status:409}));
          launched = {run_id:body.run_id, stage:body.stage, case_id:body.case_id, cases:[login,desktop], current_case:login.id,
            state:'running', results:[], lease_released:true};
          return Promise.resolve(Response.json(launched));
        }
        if (url.searchParams.has('serial')) return Promise.resolve(Response.json({runs:[
          {run_id:archive.run_id,title:'此前桌面检查',state:archive.state,created:12345678,completed:1,total:1,verdicts:{PASS:1}}
        ],next:''}));
        if (url.searchParams.get('run_id') === archive.run_id) return Promise.resolve(Response.json(archive));
        if (state.preflightFailure) {
          state.failureReads++;
          return Promise.resolve(Response.json({...launched,state:'failed',error:'视觉预检未通过',current_case:null}));
        }
        if (state.complete) return Promise.resolve(Response.json({...launched, state:'completed',
          results:[{id:login.id, verdict:'PASS', answer:'本轮登录成功'},
            {id:desktop.id, verdict:state.inconclusive ? 'INCONCLUSIVE' : 'PASS', answer:state.inconclusive ? '待核对' : '本轮桌面正常'}]}));
        return Promise.resolve(Response.json(launched));
      }
      return fetch(input, options);
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.visualNode = name => document.getElementById('board-tests-visual-' + name);
    window.visualChoose = (field, value) => {
      const picker = visualNode(field); picker.value = value; picker.dispatchEvent(new Event('change', {bubbles:true}));
    };
    document.querySelector(${JSON.stringify(board)}).click();
    document.querySelector('#b-board-tests').click();`);
  await until(() => evaluate(`Boolean(visualNode('tab'))`), 'case library');
  await evaluate(`visualNode('tab').click();`);
  await until(() => evaluate(`document.querySelector('#board-tests-visual-feedback a[href="/manage"]')?.textContent === '设置主访问密码'`),
    'visual catalog explains remote authentication');
  assert.equal(await evaluate(`visualNode('run').disabled`), true);
  await evaluate(`visualFixture.needsPassword = false; visualNode('reload').click();`);
  await until(() => evaluate(`Boolean(visualNode('case').querySelector('option[value="SCREEN"]'))`), 'visual catalog');
  assert.equal(await evaluate(`!!document.querySelector('#board-tests-visual-feedback a[href="/manage"]')`), false);
  await evaluate(`visualChoose('case','SCREEN'); visualNode('definition').open = true;`);
  assert.equal(await evaluate(`visualNode('steps').textContent`), '检查桌面状态');
  assert.equal(await evaluate(`visualNode('assertion').textContent`), '桌面正常');
  await evaluate(`visualChoose('case','CAMERA'); visualNode('camera').click(); visualChoose('case','SCREEN');`);
  assert.ok(await evaluate(`visualNode('camera-field').hidden && !visualNode('camera').checked`));
  await evaluate(`visualChoose('stage','post-setup');`);
  await until(() => evaluate(`visualNode('login').open && !visualNode('login-save').disabled`), 'editable account');
  assert.ok(await evaluate(`!visualNode('login').hidden && visualNode('case').disabled && visualNode('run').disabled`));
  const writeAccount = `visualNode('login-user').value = 'fixture';
    visualNode('login-password').value = 'fixture-only-password';
    visualNode('login-mcp').click();
    visualNode('login-save').click();`;
  await evaluate(writeAccount);
  assert.ok(await evaluate(`visualFixture.writes.length === 1 && visualNode('login-save').disabled &&
    visualNode('login-remove').disabled && !visualNode('login-password').value`));
  await evaluate(`visualFixture.replyAccount()`);
  await until(() => evaluate(`visualNode('login-status').textContent === '模拟保存失败'`), 'account error');
  await evaluate(writeAccount);
  await evaluate(`visualFixture.replyAccount()`);
  await until(() => evaluate(`!visualNode('run').disabled && !visualNode('login').open`), 'saved login enables launch');
  assert.equal(await evaluate(`visualNode('login-password').value`), '');
  // Read back saved configuration without returning test credentials.
  assert.deepEqual(await evaluate(`visualFixture.reads.map(({key,serial,connection_id}) => [key,serial,connection_id])`),
    [[boardKey, serial, connection]]);
  const loggedWrites = await evaluate(`visualFixture.writes.map(({body}) =>
    ({scope:[body.key,body.serial,body.connection_id],action:body.action,user:body.username,permission:body.allow_mcp,
      passwordMatches:body.password === 'fixture-only-password'}))`);
  assert.deepEqual(loggedWrites, [true,false].map(permission => ({
    scope:[boardKey,serial,connection],action:'save',user:'fixture',permission,passwordMatches:true,
  })));
  await evaluate(`visualNode('run').click(); visualNode('run').click();`);
  await until(() => evaluate(`visualNode('status').textContent.includes('0 / 2') &&
    visualNode('results').textContent.includes('运行中')`), 'live visual run');
  assert.ok(await evaluate(`visualNode('stage').disabled && visualNode('login-save').disabled`));
  const writes = await evaluate(`visualFixture.writes.filter(row => row.path === '/api/visual-case-run').map(({body}) => body)`);
  assert.equal(writes.length, 1);
  const {run_id, client_id, source, ...request} = writes[0];
  assert.match(run_id, /^[a-f0-9]{32}$/);
  assert.deepEqual(request, {key:boardKey,serial,connection_id:connection, revision:'visual-fixture',stage:'post-setup',
    case_id:null,camera_test_card:false});
  await evaluate(`visualFixture.complete = true`);
  await until(() => evaluate(`visualNode('status').textContent.includes('2 / 2') &&
    visualNode('results').textContent.includes('本轮登录成功') && visualNode('copy-run').value === '${run_id}'`), 'completed visual run');
  await evaluate(`visualNode('history').click()`);
  await until(() => evaluate(`Boolean(visualNode('history-list').querySelector('button'))`), 'visual history is accessible');
  await evaluate(`visualNode('history-list').querySelector('button').click()`);
  await until(() => evaluate(`!visualNode('archive').hidden && visualNode('results').textContent.includes('历史检查结果')`), 'stored visual run');
  assert.ok(await evaluate(`!visualNode('run').checkVisibility() && visualNode('history').checkVisibility()`),
    'a historical receipt must not offer to run a different selection');
  await evaluate(`visualNode('history').click()`);
  assert.ok(await evaluate(`visualNode('stage').checkVisibility()`), 'return from the run archive to the catalogue');
  await evaluate(`visualChoose('stage','desktop'); visualChoose('case','SCREEN')`);
  assert.ok(await evaluate(`!visualNode('login-first').checked && visualNode('login').hidden && !visualNode('run').disabled`));
  await evaluate(`visualFixture.delayRead=true; visualNode('login-first').click()`);
  await until(() => evaluate(`!!visualFixture.replyRead && visualNode('run').disabled`), 'await account binding');
  await evaluate(`visualChoose('case','CUSTOM'); visualFixture.delayRead=false; visualFixture.failRead=true;
    visualNode('login-first').click(); visualFixture.replyRead()`);
  await until(() => evaluate(`visualNode('launch').textContent.includes('账号暂时不可用') && visualNode('run').disabled`),
    'late account reply cannot authorize another case');
  await evaluate(`visualFixture.failRead=false; visualChoose('case','');`);
  assert.ok(await evaluate(`!visualNode('login-first')`));
  await evaluate(`visualChoose('case','SCREEN');visualNode('login-first').click()`);
  await until(() => evaluate(`visualNode('run').textContent === '登录后运行' && !visualNode('run').disabled`), 'saved account for a single desktop case');
  await evaluate(`visualFixture.inconclusive=true; visualFixture.complete=false; visualNode('run').click();visualNode('run').click()`);
  await until(() => evaluate(`visualNode('login-first').checked && visualNode('login-first').disabled &&
    visualNode('status').textContent.includes('正在登录')`), 'active run shows the sign-in choice');
  await evaluate(`visualFixture.complete=true`);
  await until(() => evaluate(`visualNode('status').textContent.includes('通过 1 · 无结论 1')`), 'counts distinguish completed from passing');
  const singleRequests = await evaluate(`visualFixture.writes.filter(row => row.body.stage === 'login-desktop').map(row => row.body)`);
  assert.equal(singleRequests.length, 1);
  const {run_id:singleId, client_id:client, source:origin, ...single} = singleRequests[0];
  assert.deepEqual(single, {key:boardKey,serial,connection_id:connection,revision:'visual-fixture',stage:'login-desktop',
    case_id:'SCREEN',login_account_revision:'a'.repeat(64),camera_test_card:false});
  assert.equal(await evaluate(`visualNode('run-id').textContent`), singleId);
  assert.ok(await evaluate(`!visualNode('login-first').checked`));
  await evaluate(`visualFixture.preflightFailure=true;visualFixture.failureReads=0;visualNode('login-first').click()`);
  await until(() => evaluate(`!visualNode('run').disabled`), 'preflight failure setup');
  await evaluate(`visualNode('run').click()`);
  await until(() => evaluate(`visualNode('status').textContent.includes('失败') &&
    visualNode('status').textContent.includes('视觉预检未通过') && visualNode('results').textContent.includes('未执行') &&
    visualNode('archive').hidden && !visualNode('run').disabled`), 'a failed run is a terminal receipt');
  assert.equal(await evaluate(`visualFixture.failureReads`), 1);
  await evaluate(`visualFixture.preflightFailure=false`);
  await evaluate(`visualFixture.stale=true; visualNode('login-first').click()`);
  await until(() => evaluate(`!visualNode('run').disabled`), 'reload binding');
  await evaluate(`visualNode('run').click()`);
  await until(() => evaluate(`visualNode('status').textContent.includes('账号版本已变化') && !visualNode('login-first').checked`),
    'stale account / no automatic retry');
  assert.equal(await evaluate(`visualFixture.writes.filter(row => row.body.stage).length`), 4);
  await evaluate(`visualFixture.stale=false; visualChoose('stage','post-setup')`);
  await until(() => evaluate(`!visualNode('login-save').disabled`), 'return to account management');
  await evaluate(`visualNode('login').open = true; visualNode('login-password').value = 'draft';
    document.getElementById('board-tests-local-tab').click();`);
  assert.equal(await evaluate(`visualNode('login-password').value`), '');
  await evaluate(`visualNode('tab').click();`);
  await until(() => evaluate(`!visualNode('login-remove').hidden && !visualNode('login-remove').disabled`), 'saved account is still available');
  await evaluate(`visualNode('login').open = true; visualNode('login-remove').click(); visualFixture.replyAccount();`);
  await until(() => evaluate(`visualNode('login-remove').hidden && visualNode('run').disabled`), 'removed account blocks login cases');
  assert.deepEqual(await evaluate(`(() => {
    const {key,serial,connection_id,action,expected_username,password} = visualFixture.writes.at(-1).body;
    return [key,serial,connection_id,action,expected_username,password === undefined];
  })()`), [boardKey,serial,connection,'remove','fixture',true]);

  // A current catalog must not fall back to the manual workflow when
  // another component still returns a legacy account.
  const beforeFixed = await evaluate('visualFixture.writes.length');
  await evaluate(`Object.assign(visualFixture,{testUser:'bianbu',legacyResponse:true});visualNode('reload').click()`);
  await until(() => evaluate(`visualNode('feedback').textContent.includes('测试账号已变化') &&
    visualNode('run').disabled && !visualNode('login-password')`), 'mixed versions block sign-in');
  await evaluate(`visualFixture.legacyResponse=false;visualFixture.inconclusive=false;visualNode('reload').click()`);
  await until(() => evaluate(`visualNode('feedback').textContent.includes('bianbu') && !visualNode('login-password') &&
    !visualNode('run').disabled`), 'test login without a saved user');
  await evaluate(`visualNode('run').click();visualNode('run').click()`);
  await until(() => evaluate(`visualNode('status').textContent.includes('2 / 2') &&
    !visualNode('run').disabled`), 'fixed user group completed');
  await evaluate(`visualChoose('stage','desktop');visualChoose('case','SCREEN')`);
  await until(() => evaluate(`visualNode('login-first').checked && !visualNode('run').disabled`), 'automatic sign-in offered for a new case');
  await evaluate(`visualNode('login-first').click();`);
  assert.equal(await evaluate(`visualNode('login-first').checked`), false);
  await evaluate(`visualNode('login-first').click();`);
  await until(() => evaluate(`visualNode('login-first').checked && !visualNode('run').disabled`), 'test user reselected');
  await evaluate(`visualNode('run').click();visualNode('run').click()`);
  await until(() => evaluate(`visualNode('status').textContent.includes('2 / 2') &&
    !visualNode('run').disabled`), 'fixed user single case completed');
  const fixed = await evaluate(`visualFixture.writes.slice(${beforeFixed})`);
  assert.deepEqual(fixed.map(({path,body})=>[path,body.stage,body.case_id,body.login_account_revision]), [
    ['/api/visual-case-run','post-setup',null,'b'.repeat(64)],
    ['/api/visual-case-run','login-desktop','SCREEN','b'.repeat(64)]
  ]);
  assert.doesNotMatch(JSON.stringify(fixed),/bianbu|password|username/);
  await evaluate(`visualChoose('stage','post-setup');visualFixture.testUser=undefined;
    visualFixture.maintenance = true; visualFixture.allowLogin = false; visualNode('reload').click();`);
  await until(() => evaluate(`visualNode('create').hidden && !visualNode('login-form') &&
    visualNode('feedback').textContent.includes('请让工位管理员允许使用专用账号')`), 'scoped account stays read-only');
  assert.equal(await evaluate(`visualNode('run').disabled`), true);
  await evaluate(`visualChoose('stage','desktop');visualChoose('case','SCREEN');`);
  assert.equal(await evaluate(`!!visualNode('login-first')`), false);
  await evaluate(`visualChoose('stage','post-setup')`);
  await until(() => evaluate(`visualNode('feedback').textContent.includes('请让工位管理员允许使用专用账号')`), 'scoped login stays disallowed');
  await evaluate(`visualFixture.allowLogin = true; visualFixture.complete = false; visualNode('reload').click();`);
  await until(() => evaluate(`!visualNode('run').disabled`), 'allowed account enables scoped launch');
  await evaluate(`visualNode('run').click();`);
  await until(() => evaluate(`visualNode('results').textContent.includes('桌面点击') &&
    visualNode('results').textContent.includes('(20, 10)')`), 'scoped live work shows original tool receipt and location');
  assert.equal(await evaluate(`visualNode('archive').hidden`), true);
  assert.equal(await evaluate(`visualFixture.liveReplay.case_id`), 'LOGIN');
  return {catalog_and_camera:true, account_error_retry:true, credential_scope:true, account_removal:true,
    single_launch:true, login_then_selected_case:true, stale_account_blocked:true, failed_run_receipt:true,
    active_and_stored_runs:true, scoped_live_steps:true, testUserWithoutConfiguration:true, mixedVersionBlocked:true};
};
