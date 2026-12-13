'use strict';
// Drive the same session list as the directory timer and the task receipt.
const assert = require('node:assert/strict');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');
const {outputFiles} = buildSync({
  entryPoints:[require.resolve('../frontend/src/browser-modules/terminal-sessions/session-list.ts')],
  bundle:true, format:'iife', globalName:'sessions', write:false,
});
const serial = {sid:'serial', kind:'serial', alive:true};
const ssh = {sid:'shared', kind:'ssh', alive:true};
function fixture() {
  const state = {key:'board', connection:'link', view:{...serial, key:'board', serial:'BOARD-A', connectionId:'link', sessionsSeq:0}};
  const opens = [], replies = [];
  const window = {
    setTimeout(callback) { state.expire = callback; return 1; }, clearTimeout() {},
    DeckLabUI:{
      byId:() => ({}), showTerminalStatus() {},
      fetch:() => new Promise(resolve => replies.push((sessions, key='board', ok=true) =>
        resolve({ok, json:async () => ({key,sessions})}))),
    },
  };
  const {createSessionList} = vm.runInNewContext(outputFiles[0].text + '\nsessions;', {window});
  const list = createSessionList({
    current:() => state.view, isCurrent:view => view != null && view === state.view,
    selected:() => state.key, connection:() => state.connection,
    createView(key, sid) { opens.push(sid); return state.view = {...state.view, key, sid, sessionsSeq:0}; },
    renderTabs() {}, resize() {}, refreshRecords() {}, startLive() {},
  });
  return {state, opens, replies, list};
}
async function exerciseReceipts() {
  for (const first of [0,1]) {
    const {opens,replies,list} = fixture();
    const clicked = list.openObserved('shared','link');
    const poll = list.refresh();
    const responses = [() => replies[0]([serial]), () => replies[1]([serial,ssh])];
    responses[first]();
    await new Promise(resolve => setImmediate(resolve));
    responses[1-first]();
    await poll;
    assert.equal(await clicked, true, 'a directory poll must not cancel a valid receipt');
    assert.deepEqual(opens, ['shared']);
  }
  for (const change of ['directory-only','view-unavailable']) {
    const {state,opens,replies,list} = fixture();
    const original = state.view;
    const clicked = list.openObserved('shared','link');
    if (change === 'directory-only') state.connection = 'another';
    else state.view = null;
    await list.refresh();
    assert.equal(await clicked, false, change);
    state.connection = 'link';
    state.view = original;
    replies[0]([serial,ssh]);
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(opens, [], change);
  }
  for (const change of ['view','key','serial','connection','generation','closed','wrong-board','denied']) {
    const {state,opens,replies,list} = fixture();
    const clicked = list.openObserved('shared','link');
    if (change === 'view') state.view = {...state.view};
    if (change === 'key') state.key = 'another';
    if (change === 'serial') state.view.serial = 'BOARD-B';
    if (change === 'connection') state.connection = state.view.connectionId = 'another';
    if (change === 'generation') state.view.sessionsSeq++;
    const poll = list.refresh();
    replies[0]([serial,ssh]);
    replies[1]([serial,{...ssh,alive:change !== 'closed'}], change === 'wrong-board' ? 'another' : 'board', change !== 'denied');
    await poll;
    assert.equal(await clicked, false, change);
    assert.deepEqual(opens, [], change);
  }
  {
    const {state,opens,replies,list} = fixture();
    const clicked = list.openObserved('shared','link');
    const polls = [list.refresh(), list.refresh(), list.refresh()];
    state.expire();
    assert.equal(await clicked, false);
    for (const reply of replies) reply([serial,ssh]);
    await Promise.all(polls);
    assert.deepEqual(opens, [], 'a timed-out observation cannot open a tab later');
  }
  {
    const {opens,replies,list} = fixture();
    const first = list.openObserved('shared','link');
    const second = list.openObserved('another','link');
    replies[1]([serial,ssh,{...ssh,sid:'another'}]);
    replies[0]([serial,ssh]);
    assert.deepEqual(await Promise.all([first,second]), [false,true]);
    assert.deepEqual(opens, ['another']);
  }
}

module.exports = async function checkReceipts() {
  const deadline = setTimeout(() => assert.fail('receipt request did not settle'), 5000);
  try { await exerciseReceipts(); }
  finally { clearTimeout(deadline); }
};

if (require.main === module) module.exports().then(() => console.log('ok - receipt and directory refresh ordering'))
  .catch(error => {console.error(error); process.exitCode = 1;});
