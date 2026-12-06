'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentComposer({evaluate, rpc, until}) {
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
    const fixture = window.composerFixture = {posts:[], finish:[], chats:{},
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
      if (url.pathname === '/api/device-agent' && options?.method === 'POST') {
        const payload = JSON.parse(options.body), turn = {id:payload.request_id, started:Date.now(), state:'running',
          message:payload.message, answer:'**流式回复**', events:[{step:'run',phase:'tool-start',tool:'call_model'}]};
        const chat = {id:payload.chat_id, board:fixture.board.serial, target:fixture.board.label, source:'web'};
        fixture.posts.push(payload); fixture.chats[payload.chat_id] = {chat, turns:[turn], previous:''};
        return new Promise(resolve => fixture.finish.push(() => {
          turn.state = 'completed'; turn.answer = '**回复结束**';
          turn.events = [{step:'run',phase:'tool-end', tool:'run_board_command', ok:true,
            sid:'adb123', channel:'adb', connection_id:payload.connection_id, exit_code:0, duration_ms:25}];
          resolve(Response.json({chat_id:payload.chat_id}));
        }));
      }
      if (url.pathname === '/api/device-agent') {
        const legacy = sessionStorage.getItem('composer-legacy') === '1';
        return Promise.resolve(Response.json({available:true, configured:true, board_commands:!legacy, terminal_observe:!legacy}));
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

  await evaluate("sessionStorage.setItem('composer-legacy','1')");
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'legacy assistant is available');
  await until(() => evaluate('!!document.querySelector(\'#grid .dev[data-key="demo-k3"]\')'), 'legacy assistant board is visible');
  await selectBoard();
  await click('#b-device-agent');
  await click('#device-agent-new');
  await evaluate(`document.querySelector('${detail}').open = true`);
  assert.deepEqual(await context(), [[false,true],[true,false],[false,'interact'],[false,false]]);
  assert.ok(await evaluate(`document.querySelector('${input('command-upgrade')}').checkVisibility()`));
  await click(input('cases')); await draft('旧执行器图形用例');
  await until(() => evaluate(`!document.querySelector('${send}').disabled`), 'legacy graphical request ready');
  await click(send);
  await until(() => evaluate('composerFixture.posts.length === 1'), 'legacy request dispatched');
  assert.deepEqual(await payload(0), ['original-connection','旧执行器图形用例',true,false,'none',true,false,true]);
  await evaluate('composerFixture.finish[0]()');
  return {ime_and_keyboard:true, explicit_tool_permissions:true, stale_connection_grants_cleared:true,
    streamed_turn_and_trace:true, shared_terminal_review:true, legacy_executor:true, graphical_archive_read_only:true};
};
