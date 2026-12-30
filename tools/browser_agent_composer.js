'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentComposer({evaluate, rpc, until, saveScreenshot}) {
  const field = '#device-agent-message', send = '#device-agent-send', form = '#device-agent-form';
  const log = '#device-agent-log', detail = '#device-agent-permissions';
  const input = name => '#device-agent-' + name;
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const enter = async (modifiers = 0) => {
    const key = {windowsVirtualKeyCode:13, code:'Enter', key:'Enter', modifiers};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', text:'\r', unmodifiedText:'\r', ...key});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', ...key});
  };
  const draft = text => evaluate(`(() => {
    const field = document.querySelector('${field}');
    field.focus(); field.value = ${JSON.stringify(text)}; field.setSelectionRange(field.value.length, field.value.length);
    field.dispatchEvent(new Event('input', {bubbles:true}));
  })()`);
  const chooseDesktop = value => evaluate(`(() => {
    const select = document.querySelector('${input('desktop')}');
    select.value = ${JSON.stringify(value)}; select.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  const context = () => evaluate(`['serial','commands','desktop','cases'].map(name => {
    const field = document.querySelector('#device-agent-' + name);
    return [field.disabled, name === 'desktop' ? field.value : field.checked];
  })`);
  const payload = number => evaluate(`(() => {
    const p = composerFixture.posts[${number}];
    return [p.connection_id, p.message, p.share_serial, p.allow_board_commands, p.desktop, p.allow_visual_cases,
      p.share_terminal, p.stream_answer];
  })()`);
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`(() => {
    const original = window.fetch;
    const fixture = window.composerFixture = {posts:[], finish:[], chats:{}, decisions:[],
      access:JSON.parse(sessionStorage.getItem('composer-access') || '{}'),
      board:{key:'demo-k3', serial:'DEMO-002', connection_id:'original-connection', label:'Pico-ITX'}};
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/devices') return original(input, options).then(async response => {
        const reply = await response.json();
        const device = reply.devices.find(device => device.key === fixture.board.key);
        if (device) Object.assign(device, fixture.board);
        fixture.reportedConnection = device?.connection_id;
        return Response.json(reply);
      });
      if (url.pathname === '/api/sessions' && url.searchParams.get('key') === fixture.board.key) {
        const sessions = [{sid:'serial', kind:'serial', alive:true}];
        if (url.searchParams.get('connection_id') === 'original-connection') sessions.push({
          sid:'adb123', kind:'adb', alive:true, actor:'device-agent/fixture',
          terminal_state:{controller:{actor:'device-agent/fixture'}, control_revision:1}});
        return Promise.resolve(Response.json({key:fixture.board.key, sessions}));
      }
      if (url.pathname === '/api/device-agent/step') {
        const body = JSON.parse(options.body);
        fixture.decisions.push(body);
        if (fixture.lost) {
          fixture.lost = false;
          return Promise.reject(new TypeError('lost response'));
        }
        const chat = Object.values(fixture.chats).find(c => c.turns.at(-1).id === body.request_id);
        const turn = chat.turns.at(-1);
        turn.state = 'completed';
        turn.answer = body.decline_case ? '停止用例助手' : '已提交原计划';
        turn.events = [{step:'run',phase:'tool-end',tool:'run_test_plan',ok:!body.decline_case,
          outcome:body.decline_case?'not-issued':'queued',request_id:'fixture-case'}];
        return Promise.resolve(Response.json({chat_id:chat.chat.id}));
      }
      if (url.pathname === '/api/device-agent' && options?.method === 'POST') {
        const payload = JSON.parse(options.body), turn = {id:payload.request_id, started:Date.now(), state:'running',
          message:payload.message, answer:'**流式回复**', events:[{step:'run',phase:'tool-start',tool:'call_model'}]};
        if (payload.allow_case_tools && fixture.updateError) {
          const error = fixture.updateError;
          delete fixture.updateError;
          return Promise.resolve(Response.json({error}, {status:423}));
        }
        const chat = {id:payload.chat_id, board:fixture.board.serial || fixture.board.key+'@'+payload.connection_id, target:fixture.board.label, source:'web'};
        fixture.posts.push(payload);
        const history = fixture.chats[payload.chat_id] ||= {chat, turns:[], previous:''};
        history.turns.push(turn);
        if (fixture.failAfterTool) {
          fixture.failAfterTool = false;
          turn.state = 'failed';
          turn.answer = '模型未在本轮工具调用次数内完成回答';
          turn.events = [{step:0, phase:'tool-end', tool:'run_board_command', ok:true,
            id:'original-receipt', channel:'serial', written:8, outcome:'acknowledged'}];
          return Promise.resolve(Response.json({error:turn.answer}, {status:502}));
        }
        if (payload.allow_case_tools) {
          turn.allow_case_tools = true;
          const steps = [{kind:'shell',case_id:'example',case_revision:3,channels:['adb','serial']},
            {kind:'visual',stage:'desktop',case_id:'window'}];
          const args = {plan:{name:'启动计算器并检查窗口',steps},steps,definitions:[
            {step:1,name:'启动应用',script:'#!/bin/sh\\ngnome-calculator',timeout:20},
            {step:2,title:'检查计算器窗口',steps:'查看新打开的窗口',desktop:'observe',assertion:'能看到数字键盘和计算结果区域'}]};
          return Promise.resolve(Response.json({allow_case_tools:true,browser_step:2,browser_method:'tools/call',
            browser_token:'original-step',case_approval:{...fixture.board,approval_id:'original-approval',
              tool:'run_test_plan',arguments:args,request_id:'fixture-case'}}));
        }
        return new Promise(resolve => fixture.finish.push(() => {
          turn.state = 'completed'; turn.answer = '**回复结束**';
          turn.events = [{step:'run',phase:'tool-end', tool:'run_board_command', ok:true,
            connection_id:payload.connection_id, duration_ms:25, ...(fixture.board.management_mode === 'port'
              ? {channel:'serial', outcome:'acknowledged', written:8} : {sid:'adb123', channel:'adb', exit_code:0})}];
          resolve(Response.json({chat_id:payload.chat_id}));
        }));
      }
      if (url.pathname === '/api/device-agent') {
        const legacy = sessionStorage.getItem('composer-legacy') === '1';
        return Promise.resolve(Response.json({available:true, configured:true, board_commands:!legacy,
          terminal_observe:!legacy, ...(!legacy && {case_tools:true, port_commands:true}), ...fixture.access}));
      }
      if (url.pathname === '/api/device-agent/chats') {
        const id = url.searchParams.get('chat_id');
        if (id === 'visual-archive') return Promise.resolve(Response.json({
          chat:{id, board:'DEMO-002', target:'Pico-ITX', source:'visual'}, previous:'',
          turns:[{id:'archived-turn', state:'completed', message:'图形检查', answer:'图形归档'}]}));
        return Promise.resolve(Response.json(fixture.chats[id] || {chats:[], next:''}));
      }
      return original(input, options);
    };
    localStorage.setItem('decklab-language', 'zh-CN');
  })()`});
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'assistant is available');
  const selectBoard = () => click('#grid .dev[data-key="demo-k3"]');
  await until(() => evaluate('!!document.querySelector(\'#grid .dev[data-key="demo-k3"]\')'), 'assistant board is visible');
  await selectBoard();
  await click('#b-device-agent');
  await click('#device-agent-new');
  assert.equal(await evaluate(`document.querySelectorAll('${field}').length`), 1);
  assert.deepEqual(await context(), [[false,true],[false,true],[false,'interact'],[false,true]]);
  assert.ok(await evaluate(`document.querySelector('${input('terminal')}').checked`));

  await draft('检查板卡');
  await until(() => evaluate(`!document.querySelector('${send}').disabled`), 'send enabled for a draft');
  await enter(8);
  assert.equal(await evaluate(`document.querySelector('${field}').value`), '检查板卡\n');
  await evaluate(`document.querySelector('${field}').dispatchEvent(
    new KeyboardEvent('keydown',{key:'Enter',isComposing:true,bubbles:true,cancelable:true}));
    document.querySelector('${field}').dispatchEvent(
    new KeyboardEvent('keydown',{key:'Enter',keyCode:229,bubbles:true,cancelable:true}));`);
  assert.equal(await evaluate('composerFixture.posts.length'), 0, 'IME confirmation never sends');

  await evaluate(`document.querySelector('${detail}').open = true`);
  await click(input('serial')); await click(input('commands')); await click(input('cases')); await chooseDesktop('observe');
  await evaluate('DeckLabDeviceAgent.selectionChanged()');
  assert.deepEqual(await context(), [[false,false],[false,false],[false,'observe'],[false,false]]);
  assert.equal(await evaluate(`document.querySelector('${detail}').open`), true);
  await enter();
  await until(() => evaluate('composerFixture.posts.length === 1'), 'keyboard submits exactly one turn');
  assert.deepEqual(await payload(0), ['original-connection','检查板卡',false,false,'observe',false,true,true]);
  assert.ok(await evaluate(`document.querySelector('${send}').disabled && !document.querySelector('${detail}').open`));
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('流式回复') &&
    document.querySelector('${log}').textContent.includes('正在执行')`), 'streaming model text and tool trace');
  await draft('忙时准备下一条'); await enter();
  assert.equal(await evaluate('composerFixture.posts.length'), 1, 'a running turn rejects another send');
  await evaluate('composerFixture.finish[0]()');
  await until(() => evaluate(`!document.querySelector('${send}').disabled &&
    document.querySelector('${log}').textContent.includes('回复结束')`), 'draft survives last turn completion');
  await evaluate(`document.querySelector('${log} details').open = true;
    document.querySelector('${log} .device-agent-replay-link').click()`);
  await until(() => evaluate(`document.querySelector('#d-tabs .on[data-kind="adb"]')?.textContent.includes('只读')`),
    'assistant record opens the original terminal without taking control');

  // A refreshed connection must not inherit permissions from an earlier approval.
  await evaluate("composerFixture.board.connection_id = 'new-connection'");
  await until(() => evaluate('composerFixture.reportedConnection === "new-connection"'), 'collector reports the reattachment');
  await evaluate('DeckLabDeviceAgent.selectionChanged()');
  assert.ok(await evaluate(`!document.querySelector('${log} .device-agent-replay-link')`),
    'a reattachment removes the link to the original terminal');
  assert.equal(await evaluate(`document.querySelector('${input('terminal')}').checked`), false);
  await click(send);
  await until(() => evaluate('composerFixture.posts.length === 2'), 'send with a new connection ID');
  assert.deepEqual(await payload(1), ['new-connection','忙时准备下一条',false,false,'none',false,false,true]);
  await evaluate('composerFixture.finish[1](); DeckLabDeviceAgent.openArchive("visual-archive")');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('图形归档')`), 'archived graphical role loads');
  assert.ok(await evaluate(`document.querySelector('${form}').hidden &&
    document.querySelector('${field}').disabled && document.querySelector('${send}').disabled`));

  await click('#device-agent-new');
  const dialog = 'dialog.device-agent-case-approval[open]';
  const propose = async (message = '先启动计算器，再让 AI 核对窗口，试跑一次') => {
    await until(() => evaluate("!!document.querySelector('#device-agent-case-tools:not(:disabled)')"), 'case assistant capability');
    await click('#device-agent-case-tools');
    assert.ok(await evaluate("document.querySelector('#device-agent-permissions').hidden"));
    await draft(message);
    await until(() => evaluate(`!document.querySelector('${send}').disabled`), 'case proposal ready');
    await click(send);
    await until(() => evaluate(`!!document.querySelector('${dialog}')`), 'preview requires user approval');
    const posts = await evaluate('composerFixture.posts.length');
    assert.deepEqual(await payload(posts-1), ['new-connection',message,false,false,'none',false,false,true]);
    assert.equal(await evaluate(`document.querySelector('${dialog}').querySelectorAll('article').length`), 2);
  };
  await propose();
  const action = await evaluate(`document.querySelector('${dialog}').innerText`);
  for (const part of ['DEMO-002','gnome-calculator','ADB','串口','远程桌面','仅观察','数字键盘']) assert.ok(action.includes(part),part);
  assert.equal(await evaluate('composerFixture.decisions.length'),0);
  if (saveScreenshot) await saveScreenshot('agent-case-review.png');
  await click(dialog+' button[value="stop"]');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('停止用例助手')`), 'user declines');
  assert.equal(await evaluate('composerFixture.decisions[0].decline_case'),true);
  const updateError = 'DeckLab 暂时无法确认更新状态，请稍后再试';
  const quoted = '提示「' + updateError + '」后，再试一次';
  await propose(quoted);
  await evaluate('composerFixture.lost = true');
  await click(dialog+' button[value="confirm"]');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('已提交原计划')`), 'lost step response recovered');
  const confirm = await evaluate('composerFixture.decisions.slice(1)');
  assert.equal(confirm.length,2);
  assert.deepEqual(confirm[0],confirm[1]);
  assert.equal(confirm[0].case_approval_id,'original-approval');
  assert.equal(confirm[0].allow_case_tools,true);
  assert.equal(confirm[0].decline_case,undefined);
  assert.equal(await evaluate(`document.querySelector('${log}').textContent.includes('gnome-calculator')`),false);
  // An update can start just before the Mac takes the case turn lock.
  await evaluate(`composerFixture.updateError = ${JSON.stringify(updateError)}`);
  await click('#device-agent-case-tools');
  await draft('核对用例');
  await click(send);
  const warning = `document.querySelector('${log} .device-agent-warning')?.textContent`;
  await until(() => evaluate(warning + ' === ' + JSON.stringify(updateError)), 'macOS update warning');
  await evaluate('DeckLabI18n.setLocale("en")');
  if (saveScreenshot) await saveScreenshot('agent-cutover-warning.png');
  assert.equal(await evaluate(warning), 'DeckLab could not confirm the update status. Try again shortly.');
  assert.equal(await evaluate(`[...document.querySelectorAll('${log} .device-agent-user')].at(-1).textContent`), quoted);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  assert.equal(await evaluate(warning), updateError);

  await propose();
  await evaluate("composerFixture.board.connection_id='third-connection'");
  await until(() => evaluate('composerFixture.reportedConnection === "third-connection"'), 'connection changed during review');
  await evaluate('DeckLabDeviceAgent.selectionChanged()');
  await click(dialog+' button[value="confirm"]');
  await until(() => evaluate('composerFixture.decisions.length === 4'), 'stale approval declined');
  assert.equal(await evaluate('composerFixture.decisions.at(-1).decline_case'),true);

  const changePort = async (id, mode) => {
    await evaluate(`Object.assign(composerFixture.board, {serial:'', connection_id:'${id}', management_mode:'${mode}'})`);
    await until(() => evaluate(`composerFixture.reportedConnection === '${id}'`), 'updated port attachment');
    await evaluate('DeckLabDeviceAgent.selectionChanged()');
  };
  await changePort('pending', 'board');
  await click('#device-agent-new');
  assert.deepEqual(await context(), [[false,true],[true,false],[true,'none'],[true,false]]);
  await changePort('port-first', 'port');
  await click('#device-agent-new');
  assert.deepEqual(await context(), [[false,true],[false,false],[true,'none'],[true,false]]);
  await click(input('commands'));
  await draft('读取版本');
  await changePort('port-next', 'port');
  assert.deepEqual(await context(), [[false,false],[false,false],[true,'none'],[true,false]]);
  await click('#device-agent-new');
  await evaluate(`document.querySelector('${detail}').open = true`);
  await click(input('commands'));
  await draft('读取版本');
  const portPost = await evaluate('composerFixture.posts.length');
  if (saveScreenshot) await saveScreenshot('agent-port.png');
  await click(send);
  await until(() => evaluate(`composerFixture.posts.length === ${portPost + 1}`), 'port request sent');
  assert.deepEqual(await payload(portPost), ['port-next','读取版本',true,true,'none',false,false,true]);
  await evaluate('composerFixture.finish.at(-1)()');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('串口已写入')`), 'serial write receipt');
  assert.equal(await evaluate(`document.querySelector('${input('commands')}').checked`), false);

  await click('#device-agent-new');
  await click(input('commands'));
  await evaluate('composerFixture.failAfterTool = true');
  await draft('检查安装界面');
  await click(send);
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('模型未在本轮')`), 'failed answer archived');
  assert.equal(await evaluate(`document.querySelector('${log}').textContent.split('模型未在本轮').length`), 2, 'display error only once');
  assert.ok(await evaluate(`document.querySelector('${log}').textContent.includes('发送「继续」')`));
  const failed = await evaluate('composerFixture.posts.at(-1)');
  await click('#device-agent-close');
  await click('#b-device-agent');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('original-receipt')`), 'failed tool receipt survives reopening');
  if (saveScreenshot) await saveScreenshot('agent-continue.png');
  await draft('继续');
  await click(send);
  await until(() => evaluate("composerFixture.posts.at(-1).message === '继续'"), 'continue in the same chat');
  const next = await evaluate('composerFixture.posts.at(-1)');
  assert.equal(next.chat_id, failed.chat_id);
  assert.notEqual(next.request_id, failed.request_id);
  assert.equal(next.allow_board_commands, false, 'a follow-up does not inherit serial input approval');
  await evaluate('composerFixture.finish.at(-1)()');
  await until(() => evaluate(`document.querySelector('${log}').textContent.includes('回复结束')`), 'new answer follows prior evidence');
  assert.ok(await evaluate(`document.querySelector('${log}').textContent.includes('original-receipt')`));
  assert.equal(await evaluate(`document.querySelector('${log}').textContent.includes('发送「继续」')`), false);

  for (const [name, access, mode, cases] of [
    ['owner', {desktop_available:true, visual_cases:true}, 'interact', true],
    ['maintainer', {can_configure:false, case_tools:false, desktop_available:true, visual_cases:false}, 'interact', false],
    ['legacy-maintainer', {can_configure:false, case_tools:false}, 'interact', false],
    ['no-desktop', {desktop_available:false, visual_cases:false}, 'none', false],
    ['no-runner', {desktop_available:true, visual_cases:false}, 'interact', false],
  ]) {
    await evaluate(`sessionStorage.setItem('composer-access', JSON.stringify(${JSON.stringify(access)}))`);
    await rpc('Page.reload');
    await until(() => evaluate(`JSON.stringify(window.composerFixture?.access) === sessionStorage.getItem('composer-access')
      && document.querySelector("#b-device-agent")?.hidden === false`), name + ' assistant');
    await until(() => evaluate('!!document.querySelector(\'#grid .dev[data-key="demo-k3"]\')'), name + ' board');
    if (name === 'maintainer') {
      await click('#b-device-agent');
      await click('#device-agent-new');
      await draft('未选板卡');
      assert.match(await evaluate("document.querySelector('#device-agent-status').innerText"), /选择可维护的在线设备/);
      assert.equal(await evaluate(`document.querySelector('${send}').disabled`), true);
      await click('#device-agent-close');
    }
    await selectBoard();
    await click('#b-device-agent');
    await click('#device-agent-new');
    await evaluate(`document.querySelector('${detail}').open = true`);
    assert.deepEqual(await context(), [[false,true],[false,true],[mode === 'none',mode],[!cases,cases]], name);
    assert.equal(await evaluate(`document.querySelector('${input('cases')}').checkVisibility()`), cases, name);
    assert.equal(await evaluate("!!document.querySelector('#device-agent-case-tools')"), access.case_tools !== false);
    const note = await evaluate(`document.querySelector('${detail}').innerText`);
    assert.equal(note.includes('桌面组件'), name === 'no-desktop', name);
    assert.equal(note.includes('图形用例执行器'), name === 'no-runner', name);
    if (saveScreenshot && name !== 'legacy-maintainer') await saveScreenshot('agent-' + name + '.png');
    await draft('读取板卡状态');
    await click(send);
    await until(() => evaluate('composerFixture.posts.length === 1'), name + ' ordinary request');
    assert.deepEqual(await payload(0), ['original-connection','读取板卡状态',true,true,mode,cases,true,true], name);
    await evaluate('composerFixture.finish[0]()');
  }
  await evaluate("sessionStorage.removeItem('composer-access'); sessionStorage.setItem('composer-legacy','1')");
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'legacy assistant is available');
  await until(() => evaluate('!!document.querySelector(\'#grid .dev[data-key="demo-k3"]\')'), 'legacy assistant board is visible');
  await selectBoard();
  await click('#b-device-agent');
  await click('#device-agent-new');
  await evaluate(`document.querySelector('${detail}').open = true`);
  assert.deepEqual(await context(), [[false,true],[true,false],[false,'interact'],[false,false]]);
  assert.ok(await evaluate(`document.querySelector('${input('command-upgrade')}').checkVisibility()`));
  assert.equal(await evaluate("!!document.querySelector('#device-agent-case-tools')"),false);
  await click(input('cases')); await draft('旧执行器图形用例');
  await until(() => evaluate(`!document.querySelector('${send}').disabled`), 'legacy graphical request ready');
  await click(send);
  await until(() => evaluate('composerFixture.posts.length === 1'), 'legacy request dispatched');
  assert.deepEqual(await payload(0), ['original-connection','旧执行器图形用例',true,false,'none',true,false,true]);
  await evaluate('composerFixture.finish[0]()');
  await changePort('legacy-port', 'port');
  await click('#device-agent-new');
  assert.deepEqual(await context(), [[false,true],[true,false],[true,'none'],[true,false]]);
  return {port_commands:true, case_assistant_review:true, same_step_retry:true, failed_turn_continuation:true, ime_and_keyboard:true, explicit_tool_permissions:true, stale_connection_grants_cleared:true,
    streamed_turn_and_trace:true, shared_terminal_review:true, legacy_executor:true, graphical_archive_read_only:true,
    maintainer_chat:true, missing_desktop:true, missing_runner:true};
};
