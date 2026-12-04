'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentDirectory({evaluate, rpc, until}) {
  const open = '#b-device-agent', close = '#device-agent-close', toggle = '#device-agent-history-toggle';
  const directory = '#device-agent-history', filter = '#device-agent-source', search = '#device-agent-search';
  const status = '#device-agent-list-status', more = '#device-agent-more-chats';
  const rows = '#device-agent-chat-list button', restricted = '#device-agent-restricted';
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const input = (selector, event, value) => evaluate(`(() => {
    const field = document.querySelector(${JSON.stringify(selector)});
    field.value = ${JSON.stringify(value)};
    field.dispatchEvent(new Event(${JSON.stringify(event)}, {bubbles:true}));
  })()`);
  const titles = () => evaluate(`Array.from(document.querySelectorAll('${rows} strong'), row => row.textContent)`);
  const pending = (before = '', q = '', source = '') => until(() => evaluate(
    `directoryFixture.pending.some(request => request.before === ${JSON.stringify(before)} &&
      request.q === ${JSON.stringify(q)} && request.source === ${JSON.stringify(source)})`),
    'directory request ' + JSON.stringify({before,q,source}));
  const resolve = (result, {before = '', q = '', source = '', code = 200} = {}) => evaluate(`(() => {
    const list = directoryFixture.pending;
    const index = list.findIndex(request => request.before === ${JSON.stringify(before)} &&
      request.q === ${JSON.stringify(q)} && request.source === ${JSON.stringify(source)});
    const request = list.splice(index, 1)[0];
    request.resolve(Response.json(${JSON.stringify(result)}, {status:${code}}));
    return !!request.signal?.aborted;
  })()`);
  const chat = (id, title, source = 'web') => ({
    id, title, source, target:'Pico-ITX', board:'DEMO-002', state:'completed', updated:Date.now(),
  });
  const webChat = chat('fixture-web', '助手检查');
  const visualChat = chat('fixture-visual', '桌面检查 <img src=invalid>', 'visual');
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`(() => {
    const original = window.fetch;
    const fixture = window.directoryFixture = {pending:[], chatReads:[], writes:0, holdChats:false};
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/device-agent') {
        if (options?.method === 'POST') fixture.writes++;
        return Promise.resolve(Response.json({available:true, configured:true, board_commands:true, terminal_observe:true}));
      }
      if (url.pathname !== '/api/device-agent/chats') return original(input, options);
      if (url.searchParams.get('chat_id') === 'fixture-visual') {
        if (fixture.holdChats || url.searchParams.has('before')) return new Promise(resolve => fixture.chatReads.push({
          resolve, before:url.searchParams.get('before'), signal:options?.signal,
        }));
        return Promise.resolve(Response.json({chat:${JSON.stringify(visualChat)},
          turns:[{id:'archived', state:'completed', message:'检查所选板卡', answer:'图形用例的原始归档'}], previous:''}));
      }
      // Deliberately allow a cancelled request to complete, as it may already be on the wire.
      return new Promise(resolve => fixture.pending.push({resolve, signal:options?.signal,
        before:url.searchParams.get('before'), q:url.searchParams.get('q'), source:url.searchParams.get('source')}));
    };
    localStorage.setItem('decklab-language', 'zh-CN');
  })()`});
  await rpc('Page.reload');
  await until(() => evaluate(`document.querySelector('${open}')?.hidden === false`), 'device assistant entry');
  await click(open);
  await pending();
  assert.ok(await evaluate(`document.activeElement.id === 'device-agent-search' &&
    document.querySelectorAll('${search}').length === 1 && document.querySelector('${status}').textContent === '正在读取会话…'`));
  await resolve({chats:[webChat], next:'page-2'});
  await until(() => evaluate(`document.querySelector('${more}').checkVisibility()`), 'conversation cursor ready');
  await evaluate(`document.querySelector('${more}').click(); document.querySelector('${more}').click()`);
  await pending('page-2');
  assert.equal(await evaluate('directoryFixture.pending.length'), 1, 'one request per cursor');
  await resolve({chats:[webChat, visualChat], next:'page-3'}, {before:'page-2'});
  await until(() => evaluate(`document.querySelectorAll('${rows}').length === 2`), 'second page appended without duplicate');
  assert.deepEqual(await titles(), [webChat.title, visualChat.title]);
  assert.equal(await evaluate(`document.querySelector('${directory} img') === null`), true);
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.ok(await evaluate(`document.querySelector('${search}').placeholder === 'Search conversations or devices' &&
    document.querySelector('${rows}:last-child').textContent.includes('Graphical test runs')`));
  assert.deepEqual(await titles(), [webChat.title, visualChat.title]);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');

  await click(more);
  await pending('page-3');
  await input(search, 'input', 'previous');
  await pending('', 'previous');
  await input(filter, 'change', 'visual');
  await pending('', 'previous', 'visual');
  assert.equal(await resolve({chats:[webChat], next:''}, {before:'page-3'}), true);
  assert.equal(await resolve({chats:[webChat], next:''}, {q:'previous'}), true);
  await resolve({chats:[], next:''}, {q:'previous', source:'visual'});
  await until(() => evaluate(`document.querySelector('${status}').textContent === '没有匹配的会话'`), 'filtered empty state');
  assert.deepEqual(await titles(), []);

  await input(search, 'input', 'Pico-ITX');
  await pending('', 'Pico-ITX', 'visual');
  await click(close);
  assert.equal(await resolve({chats:[webChat], next:''}, {q:'Pico-ITX', source:'visual'}), true);
  await click(open);
  assert.ok(await evaluate(`document.activeElement.id === 'device-agent-search' &&
    document.activeElement.value === 'Pico-ITX' && document.querySelector('${filter}').value === 'visual'`));
  await pending('', 'Pico-ITX', 'visual');
  await resolve({chats:[visualChat], next:''}, {q:'Pico-ITX', source:'visual'});
  await until(() => evaluate(`document.querySelector('${rows}')?.textContent.includes('图形用例执行')`), 'graphical case archive');
  await click(rows);
  await until(() => evaluate(`document.querySelector('#device-agent-log').textContent.includes('图形用例的原始归档')`),
    'original archived conversation opens');
  assert.ok(await evaluate(`document.querySelector('#device-agent-form').hidden &&
    document.querySelector('#device-agent-title').textContent === '图形用例执行器' && !directoryFixture.writes`));

  const waitForChatRead = (count, description) => until(() => evaluate(`directoryFixture.chatReads.length === ${count}`), description);
  const finishChatRead = (index, reply) => evaluate(`(() => {
    const read = directoryFixture.chatReads[${index}];
    read.resolve(Response.json(${JSON.stringify(reply)}));
    return !!read.signal?.aborted;
  })()`);
  const fresh = {chat:visualChat, turns:[{id:'current',state:'completed',message:'当前检查',answer:'当前归档内容'}],
    previous:'older-cursor'};
  await evaluate('directoryFixture.holdChats = true');
  await click(close);
  assert.equal(await evaluate(`document.activeElement.id`),'b-device-agent');
  await click(open);
  assert.equal(await evaluate(`document.querySelector('${open}').getAttribute('aria-expanded')`),'true');
  await waitForChatRead(1, 'first visit reads the archived conversation');
  await click(close);
  await click(open);
  await waitForChatRead(2, 'reopening makes a fresh read for the same conversation');
  await finishChatRead(1, fresh);
  assert.equal(await finishChatRead(0,{chat:webChat, turns:[
    {id:'stale',state:'completed',message:'其他会话',answer:'过期的可写对话'}], previous:''}),true);
  await until(() => evaluate(`document.querySelector('#device-agent-log').textContent.includes('当前归档内容')`),'latest conversation snapshot stays visible');
  assert.ok(await evaluate(`document.querySelector('#device-agent-form').hidden &&
    !document.querySelector('#device-agent-log').textContent.includes('过期的可写对话') &&
    document.querySelector('#device-agent-title').textContent === '图形用例执行器'`));

  await click('.device-agent-earlier');
  await waitForChatRead(3, 'archive pagination request starts');
  await click(close);
  await click(open);
  await waitForChatRead(4, 'reopening reads the archive head again');
  await finishChatRead(3,fresh);
  assert.equal(await finishChatRead(2,{chat:visualChat,turns:[
    {id:'old-stale',state:'completed',message:'已取消的游标',answer:'过期的历史消息'}],previous:''}),true);
  await evaluate('new Promise(requestAnimationFrame)');
  assert.ok(await evaluate(`!document.querySelector('#device-agent-log').textContent.includes('过期的历史消息')`),
    'a history response from a closed visit cannot append to the reopened conversation');
  await until(() => evaluate(`document.querySelector('.device-agent-earlier')?.disabled === false`), 'older messages available again');
  await click('.device-agent-earlier');
  await waitForChatRead(5, 'retry original older page');
  assert.equal(await finishChatRead(4,{chat:visualChat,turns:[
    {id:'original-old',state:'completed',message:'原有记录',answer:'有效的历史消息'}],previous:''}),false);
  await until(() => evaluate(`document.querySelector('#device-agent-log').textContent.includes('有效的历史消息')`),'original archive remains pageable');

  await click(toggle);
  await pending('', 'Pico-ITX', 'visual');
  await resolve({chats:[visualChat], next:'protected-page'}, {q:'Pico-ITX', source:'visual'});
  await until(() => evaluate(`document.querySelector('${more}').checkVisibility() &&
    document.querySelector('${rows}').getAttribute('aria-current') === 'true'`), 'selected conversation and more button');
  await click(more);
  await pending('protected-page', 'Pico-ITX', 'visual');
  await resolve({error:'需要主访问凭证'}, {before:'protected-page', q:'Pico-ITX', source:'visual', code:403});
  await until(() => evaluate(`document.querySelector('${restricted}').checkVisibility() && document.querySelector('${directory}').hidden`),
    'directory and saved rows hidden after access expires');
  assert.deepEqual(await titles(), []);
  assert.equal(await evaluate(`document.querySelector('${search}') === null && directoryFixture.writes === 0`), true);
  await evaluate('DeckLabDeviceAgent.openArchive("fixture-visual")');
  assert.equal(await evaluate('directoryFixture.chatReads.length'), 5,'a denied sidebar cannot read an archive');
  assert.equal(await evaluate('document.activeElement.id'), 'device-agent-close');
  return {stable_input_and_role:true, pages_preserved:true, stale_results_ignored:true,
    graphical_archive_read_only:true, clears_rows_on_forbidden:true, writes:0,
    same_conversation_reopen_ignores_retired_reads:true, archive_paging_survives_reopen:true};
};
