'use strict';
const assert = require('node:assert/strict');

module.exports = async function terminalComposer({evaluate, rpc, until, boardKey, boardSerial, otherKey}) {
  const sid = 'ssh-composer-fixture';
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const request = window.fetch.bind(window);
    const board = ${JSON.stringify(boardKey)}, sid = ${JSON.stringify(sid)};
    const controller = {actor:'device-agent/composer-fixture',client_id:''};
    const terminal_state = {controller, control_revision:1};
    window.composerWrites = [];
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (url.pathname === '/api/session-send') {
        window.composerWrites.push(JSON.parse(options.body));
        return Promise.resolve(Response.json({ok:true}));
      }
      if (url.pathname === '/api/sessions' && url.searchParams.get('key') === board) {
        return Promise.resolve(Response.json({key:board, sessions:[
          {sid:'serial',kind:'serial'}, {sid,kind:'ssh',actor:controller.actor,terminal_state}]}));
      }
      if (url.pathname === '/api/session' && url.searchParams.get('sid') === sid) {
        return Promise.resolve(Response.json({key:board,sid,alive:true,
          off:Number(url.searchParams.get('off')),data_b64:'',terminal_writable:false,terminal_state}));
      }
      return request(input, options);
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.composerNode = id => document.getElementById(id);
    document.querySelector(${JSON.stringify(board)}).click();`);
  await until(() => evaluate(`composerNode('d-in')?.parentElement.id === 'terminal-composer' &&
    !composerNode('d-in').disabled && document.querySelector('.xterm-helper-textarea')`), 'terminal composer mounted');
  await evaluate(`window.composerInput = composerNode('d-in'); composerInput.focus();
    composerInput.value = '测试命令';
    composerInput.dispatchEvent(new CompositionEvent('compositionstart', {bubbles:true}));`);
  const press = flags => evaluate(`composerInput.dispatchEvent(new KeyboardEvent('keydown',
    {key:'Enter',bubbles:true,cancelable:true,...${JSON.stringify(flags)}}))`);
  assert.ok(await press({isComposing:true}));
  assert.ok(await press({}));
  await evaluate(`composerInput.dispatchEvent(new CompositionEvent('compositionend', {bubbles:true}));`);
  assert.ok(await press({keyCode:229}));
  assert.deepEqual(await evaluate(`[composerInput.value, composerWrites.length, document.activeElement === composerInput]`),
    ['测试命令',0,true]);
  const enter = {key:'Enter',code:'Enter',windowsVirtualKeyCode:13,nativeVirtualKeyCode:13};
  await rpc('Input.dispatchKeyEvent', {type:'keyDown',text:'\r',unmodifiedText:'\r',...enter});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp',...enter});
  const sent = async (position, text) => {
    await until(() => evaluate(`composerWrites.length > ${position}`), 'validated terminal input');
    assert.deepEqual(await evaluate(`(() => {
      const {key,serial,sid,data} = composerWrites[${position}];
      return [key,serial,sid,data];
    })()`), [boardKey,boardSerial,'serial',text]);
  };
  await sent(0,'测试命令\r');
  assert.equal(await evaluate(`composerInput.value`),'');
  await evaluate(`composerInput.value = 'prefilled by history'; composerNode('b-send').click()`);
  await sent(1,'prefilled by history\r');
  await evaluate(`composerNode('b-cr').click()`);
  await sent(2,'\r');
  await evaluate(`composerNode('b-ctrlc').click()`);
  await sent(3,'\x03');

  await evaluate("document.querySelector('.xterm-helper-textarea').focus()");
  await rpc('Input.dispatchKeyEvent', {type:'char',text:'a',unmodifiedText:'a',key:'a',code:'KeyA'});
  await sent(4,'a');
  await evaluate(`composerNode('d-kbd').click()`);
  await rpc('Input.dispatchKeyEvent', {type:'char',text:'b',unmodifiedText:'b',key:'b',code:'KeyB'});
  await evaluate(`composerInput.value = '只用整行'; composerNode('b-send').click()`);
  await sent(5,'只用整行\r');
  assert.equal(await evaluate(`composerWrites.length`),6);

  await until(() => evaluate(`Boolean(document.querySelector('#d-tabs [data-kind="ssh"]'))`), 'shared terminal tab');
  await evaluate(`composerInput.value = '旧会话'; document.querySelector('#d-tabs [data-kind="ssh"]').click();`);
  await until(() => evaluate(`composerInput.disabled`), 'spectator input disabled');
  assert.deepEqual(await evaluate(`[composerInput.value, composerInput === composerNode('d-in'),
    composerNode('b-send').disabled, composerNode('b-cr').disabled, composerNode('b-ctrlc').disabled]`),
    ['',true,true,true,true]);
  await evaluate(`composerInput.value = '不能发送'; composerNode('b-send').click();
    composerNode('b-cr').click(); composerNode('b-ctrlc').click();`);
  assert.equal(await evaluate(`composerWrites.length`),6);

  await evaluate(`document.querySelector(${JSON.stringify('[data-key="' + otherKey + '"]')}).click()`);
  await until(() => evaluate(`composerInput === composerNode('d-in') && !composerInput.disabled`), 'same input after board switch');
  assert.deepEqual(await evaluate(`[composerInput.value, composerWrites.length, composerNode('d-kbd').checked]`), ['',6,false]);
  return {ime_enter_ignored:true, real_enter_sends_once:true, command_prefill_and_raw_shortcuts:true,
    direct_keyboard_preserved:true, read_only_and_board_switch_stable:true, verified_writes:6};
};
