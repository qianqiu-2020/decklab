'use strict';
const assert = require('node:assert/strict');

module.exports = async function terminalControls({evaluate, rpc, until, boardKey, boardSerial}) {
  const sid = 'ssh-control-fixture', previousActor = 'device-agent/test123';
  const previousLabel = previousActor.slice(-6);
  const takeover = '#b-takeover', release = '#b-release-session';
  const serialTab = '#d-tabs [data-kind="serial"]', sshTab = '#d-tabs [data-kind="ssh"]';
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const enter = async selector => {
    await evaluate(`document.querySelector(${JSON.stringify(selector)}).focus()`);
    const input = {key:'Enter', code:'Enter', windowsVirtualKeyCode:13, nativeVirtualKeyCode:13};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', text:'\r', unmodifiedText:'\r', ...input});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', ...input});
  };
  await evaluate(`(() => {
    const board = ${JSON.stringify(boardKey)}, sid = ${JSON.stringify(sid)};
    const original = window.fetch, source = window.EventSource;
    const remote = {actor:${JSON.stringify(previousActor)},client_id:''};
    const fixture = window.terminalControlFixture = {calls:[], pending:[], reads:0, inputPosts:0,
      controller:remote, revision:2, original, source};
    window.EventSource = undefined;
    const writable = () => fixture.controller.actor === 'web' && fixture.controller.client_id === DeckLabUI.clientId;
    const state = () => ({controller:fixture.controller, control_revision:fixture.revision,
      release_supported:true, return_controller:writable() ? remote : null});
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.searchParams.get('key') === board && url.pathname === '/api/sessions') {
        fixture.reads++;
        return Promise.resolve(Response.json({sessions:[{sid:'serial',kind:'serial'},
          {sid,kind:'ssh',actor:remote.actor,ip:'192.0.2.42',terminal_state:state()},
          {sid:'adb123',kind:'adb',actor:'web',ip:'usb-fixture',
            terminal_state:{controller:{actor:'web',client_id:'mcp-fixture-remote'},control_revision:1}}]}));
      }
      if (url.searchParams.get('sid') === sid && url.pathname === '/api/session') {
        return Promise.resolve(Response.json({key:board, sid, alive:true,
          off:Number(url.searchParams.get('off')), data_b64:'', terminal_writable:writable(), terminal_state:state()}));
      }
      if (url.pathname === '/api/session-send' && JSON.parse(options?.body || '{}').sid === sid) {
        fixture.inputPosts++;
        return Promise.resolve(Response.json({ok:false, error:'unexpected terminal input'}, {status:400}));
      }
      if (['/api/session-takeover','/api/session-release'].includes(url.pathname)) {
        const payload = JSON.parse(options.body);
        fixture.calls.push({path:url.pathname, payload});
        return new Promise(resolve => fixture.pending.push(success => {
          if (!success) {
            resolve(Response.json({error:'模拟接管冲突', ok:false, terminal_state:state()}, {status:409}));
            return;
          }
          fixture.revision++;
          fixture.controller = url.pathname.endsWith('takeover') ? {actor:'web',client_id:DeckLabUI.clientId} : remote;
          resolve(Response.json({ok:true,sid,terminal_writable:writable(),terminal_state:state()}));
        }));
      }
      return original(input, options);
    };
  })()`);
  try {
    await click('#grid [data-key="' + boardKey + '"]');
    await until(() => evaluate(`!!document.querySelector('${sshTab}')`), 'shared SSH tab is present');
    assert.ok(await evaluate(`(() => {
      const adb = document.querySelector('#d-tabs [data-kind="adb"]');
      return adb?.textContent.includes('只读') && adb.title.includes('远程 MCP');
    })()`));
    await click(sshTab);
    await until(() => evaluate(`!document.querySelector('${takeover}').hidden &&
      document.querySelector('#d-in').disabled && document.querySelector('#terminal-controller').textContent.includes(${JSON.stringify(previousLabel)})`),
    'spectator and original controller appear');
    assert.equal(await evaluate(`document.querySelectorAll('${takeover}').length`), 1);
    await enter(takeover);
    await until(() => evaluate('terminalControlFixture.calls.length === 1'), 'one keyboard takeover request');
    await click(takeover);
    assert.deepEqual(await evaluate(`[terminalControlFixture.calls.length,document.querySelector('${takeover}').disabled]`), [1,true],
      'the same control cannot send a second takeover during the first');
    await evaluate('terminalControlFixture.pending.shift()(false)');
    await until(() => evaluate(`!document.querySelector('${takeover}').disabled &&
      document.querySelector('#d-status').textContent.includes('模拟接管冲突')`), 'a failed takeover can be retried');
    await click(takeover);
    await until(() => evaluate('terminalControlFixture.calls.length === 2'), 'explicit retry');
    const sent = await evaluate('terminalControlFixture.calls[1]');
    assert.equal(sent.payload.key, boardKey);
    assert.equal(sent.payload.serial, boardSerial);
    assert.equal(sent.payload.sid, sid);

    await click(serialTab);
    assert.equal(await evaluate(`document.querySelector('${takeover}').hidden`), true);
    await click(sshTab);
    await until(() => evaluate(`!document.querySelector('${takeover}').hidden &&
      document.querySelector('${takeover}').disabled`), 'a reopened tab shares the in-flight operation');
    await click(takeover);
    assert.equal(await evaluate('terminalControlFixture.calls.length'), 2);
    await evaluate('terminalControlFixture.readsBefore = terminalControlFixture.reads; terminalControlFixture.pending.shift()(true)');
    await until(() => evaluate(`terminalControlFixture.reads > terminalControlFixture.readsBefore &&
      !document.querySelector('${release}').hidden && !document.querySelector('${release}').disabled &&
      !document.querySelector('#d-in').disabled && document.querySelector('#release-session-label').textContent === '交还 Agent'`),
    'a reopened view reads the current controller after the original action settles');
    assert.doesNotMatch(await evaluate("document.querySelector('#d-status').textContent"), /已接管 SSH 输入/);
    assert.ok(await evaluate(`document.querySelector('#terminal-controller').textContent.endsWith(DeckLabUI.clientId.slice(-6)) &&
      document.querySelector('#release-session-icon').getAttribute('href').endsWith('#i-switch')`));
    await enter(release);
    await until(() => evaluate('terminalControlFixture.calls.length === 3'), 'keyboard hands back the same SSH session');
    const returned = await evaluate('terminalControlFixture.calls[2]');
    assert.equal(returned.path, '/api/session-release');
    assert.equal(returned.payload.sid, sid);
    assert.equal(returned.payload.control_revision, 3);
    await click(release);
    assert.equal(await evaluate('terminalControlFixture.calls.length'), 3);
    await evaluate('terminalControlFixture.pending.shift()(true)');
    await until(() => evaluate(`document.querySelector('${release}').hidden &&
      !document.querySelector('${takeover}').hidden && document.querySelector('#d-in').disabled &&
      document.querySelector('#terminal-controller').textContent.includes(${JSON.stringify(previousLabel)})`), 'hand-back restores the spectator view');
    assert.equal(await evaluate('terminalControlFixture.inputPosts'), 0);
    return {duplicate_takeover_blocked:true, failed_takeover_retried:true, reopened_session_reconciled:true,
      keyboard_handback:true, inactive_mcp_session_is_readonly:true, control_posts:3, board_input_posts:0};
  } finally {
    await evaluate('window.fetch = terminalControlFixture.original; window.EventSource = terminalControlFixture.source;');
  }
};
