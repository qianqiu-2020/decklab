'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

function fixture() {
  const builtin = {id:'suspend', kind:'builtin', name:'内置模拟用例', steps:['准备模拟日志']};
  const cases = new Map([[builtin.id, builtin]]);
  const mock = {posts:[], reads:0, denyRead:false, holdSave:false, pending:null};
  mock.serve = (req, res, url, json) => {
    if (req.method === 'GET' && url.pathname === '/api/hardware' && url.searchParams.has('test_cases')) {
      json({test_cases:[builtin.id]});
      return true;
    }
    if (url.pathname !== '/api/board-test-cases') return false;
    if (req.method === 'GET') {
      mock.reads++;
      res.statusCode = mock.denyRead ? 403 : 200;
      json(mock.denyRead ? {error:'只有主访问凭证可以查看用例'} : {cases:[...cases.values()]});
    } else if (req.method === 'POST') {
      let buffer = '';
      req.on('data', chunk => {buffer += chunk;});
      req.on('end', () => {
        const payload = JSON.parse(buffer);
        mock.posts.push(payload);
        const reply = (status = 200) => {
          res.statusCode = status;
          if (status === 403) return json({error:'只有主访问凭证可以保存用例'});
          if (Object.keys(payload).some(key => !['id','name','commands','timeout','revision'].includes(key))) {
            res.statusCode = 400;
            return json({error:'无法识别用例字段'});
          }
          const id = payload.id || 'shell-' + String(mock.posts.length).padStart(24, '0');
          const item = {...payload, id, kind:'shell', revision:(payload.revision || 0) + 1,
            script:''};
          cases.set(id, item);
          json({case:item});
        };
        if (mock.holdSave) {
          mock.holdSave = false;
          mock.pending = status => {mock.pending = null; reply(status);};
        } else reply();
      });
    } else {
      res.statusCode = 405;
      json({error:'Unsupported method'});
    }
    return true;
  };
  return mock;
}

async function run({evaluate, rpc, out, mock, posts}) {
  const selector = suffix => '#board-tests-' + suffix;
  const element = sel => 'document.querySelector(' + JSON.stringify(sel) + ')';
  const el = suffix => element(selector(suffix));
  const click = suffix => evaluate(el(suffix) + '.click()');
  const rows = selector('commands') + ' > section';
  const row = (i, control) => rows + ':nth-child(' + i + ') ' + control;
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  const frames = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  const receipts = [];
  async function until(check, message) {
    for (let n = 0; n < 100; n++) {
      if (await check()) return;
      await wait(50);
    }
    throw new Error('Timed out: ' + message);
  }
  const visible = suffix => evaluate('!!' + el(suffix) + '?.getClientRects().length');
  async function fill(sel, value) {
    await evaluate(`(() => {
      const input = ${element(sel)};
      input.focus();
      input.value = ${JSON.stringify(value)};
      input.dispatchEvent(new Event('input',{bubbles:true}));
      input.dispatchEvent(new Event('change',{bubbles:true}));
    })()`);
  }
  async function openBoard(key) {
    await evaluate(element('#grid [data-key="' + key + '"]') + '.click()');
    await until(() => evaluate('!' + element('#b-board-tests') + '.hidden'), 'normal case-library entry');
    await evaluate(element('#b-board-tests') + '.click()');
    await until(() => evaluate(el('dialog') + '.open'), 'local case library');
  }
  async function record(name) {
    const {data} = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, name + '.png'), Buffer.from(data, 'base64'));
    receipts.push(name);
  }
  const newCase = async () => {
    await until(() => evaluate('!' + el('new-case') + '.disabled'), 'authorized case creation');
    await click('new-case');
    await evaluate("document.getElementById('case-start-board').click();document.getElementById('case-command-mode').click()");
    await until(() => visible('case-form'), 'case editor');
  };

  await openBoard('milkv2');
  await newCase();
  assert.equal(await evaluate('document.activeElement.id'), 'board-tests-case-name');
  assert.equal(await evaluate(element(row(1, 'button')) + '.hidden'), true);
  await evaluate(`for (let n = 1; n < 17; n++) ${el('add-command')}.click()`);
  assert.equal(await evaluate(`document.querySelectorAll('${rows}').length`), 16);
  assert.equal(await evaluate(el('add-command') + '.disabled'), true);
  await evaluate(`for (let n = 0; n < 15; n++) document.querySelector('${rows}:last-child button').click()`);
  assert.equal(await evaluate(element(row(1, 'button')) + '.hidden'), true);
  assert.equal(await evaluate(`document.querySelectorAll('${rows}').length`), 1);
  assert.equal(await evaluate(el('add-command') + '.disabled'), false);
  await click('save-case');
  assert.equal(mock.posts.length, 0);
  const name = 'Shell <fixture> & readback';
  const steps = [{command:"printf '%s\\n' '<simulated>'", expected:'<serial-ready>'},
    {command:'printf done', expected:'done & ready'}];
  await fill(selector('case-name'), name);
  await fill(selector('case-timeout'), '45');
  await fill(row(1, 'textarea'), steps[0].command);
  await fill(row(1, 'input'), steps[0].expected);
  await click('add-command');
  assert.equal(await evaluate('document.activeElement === ' + element(row(2, 'textarea'))), true);
  await fill(row(2, 'textarea'), 'unused command');
  await click('add-command');
  await fill(row(3, 'textarea'), steps[1].command);
  await fill(row(3, 'input'), steps[1].expected);
  await evaluate(element(row(2, 'button')) + '.click()');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${rows} strong'), n => n.textContent)`), ['命令 1','命令 2']);
  assert.equal(await evaluate(element(row(2, 'textarea')) + '.value'), steps[1].command);
  await record('01-case-command-rows');

  mock.holdSave = true;
  await evaluate(el('save-case') + '.click();' + el('save-case') + '.click()');
  await until(() => !!mock.pending, 'one catalogue save arrives');
  assert.equal(await evaluate(el('save-case') + '.disabled'), true);
  assert.deepEqual(mock.posts, [{name, commands:steps, timeout:45}]);
  const revisedName = name + ' · 继续编辑';
  await fill(selector('case-name'), revisedName);
  mock.pending();
  await until(() => evaluate('!' + el('save-case') + '?.disabled && !' + el('edit-status') + '?.textContent'), 'newly assigned revision available');
  assert.equal(await visible('case-form'), true);
  assert.equal(await evaluate(el('case-name') + '.value'), revisedName);
  await record('02-keep-edits-during-create');
  const id = await evaluate(el('case') + '.value');
  assert.match(id, /^shell-[0-9]{24}$/);
  await click('save-case');
  await until(() => visible('definition-view'), 'saved case readback');
  assert.deepEqual(mock.posts[1], {name:revisedName, commands:steps, timeout:45, id, revision:1});
  assert.equal(await evaluate('document.querySelector("#board-tests-local-controls h3").textContent'), revisedName);
  assert.equal(await evaluate(el('definition-title') + '.textContent'), '步骤与预期');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#board-tests-case-steps pre'), n => n.textContent)`), steps.map(s => s.command));
  assert.equal(await evaluate(el('case-steps') + '.querySelector("simulated")'), null);
  await record('03-saved-definition');

  await click('edit-case');
  await fill(selector('case-name'), '权限变更时保留草稿');
  mock.holdSave = true;
  await click('save-case');
  await until(() => !!mock.pending, 'edit POST received');
  assert.deepEqual(mock.posts[2], {name:'权限变更时保留草稿', commands:steps, timeout:45, id, revision:2});
  mock.pending(403);
  await until(() => evaluate(el('edit-status') + '.textContent.includes("主访问凭证")'), 'permission error text');
  assert.equal(await evaluate(el('case-name') + '.value'), '权限变更时保留草稿');
  assert.equal(await evaluate(el('save-case') + '.disabled'), false);
  await record('04-save-permission-change');

  mock.holdSave = true;
  await click('save-case');
  await until(() => !!mock.pending, 'retry held during further editing');
  await fill(selector('case-name'), '回执等待期间继续编辑');
  mock.pending();
  await until(() => evaluate('!' + el('save-case') + '?.disabled && !' + el('edit-status') + '?.textContent'), 'saved revision available for next edit');
  assert.equal(await visible('case-form'), true);
  assert.equal(await evaluate(el('case-name') + '.value'), '回执等待期间继续编辑');
  await record('05-keep-edits-during-save');

  mock.holdSave = true;
  await click('save-case');
  await until(() => !!mock.pending, 'updated revision before switching board');
  assert.deepEqual(mock.posts[4], {name:'回执等待期间继续编辑', commands:steps, timeout:45, id, revision:3});
  await click('close');
  await frames();
  await openBoard('musepi2');
  await newCase();
  await fill(selector('case-name'), '保留第二块板的草稿');
  const catalogueEntries = () => evaluate("performance.getEntriesByType('resource').filter(e => new URL(e.name).pathname === '/api/board-test-cases').length");
  const entriesBeforeLateReply = await catalogueEntries();
  mock.pending();
  await until(async () => await catalogueEntries() > entriesBeforeLateReply, 'browser receives the stale save');
  await frames();
  assert.equal(await visible('case-form'), true);
  assert.equal(await evaluate(el('case-name') + '.value'), '保留第二块板的草稿');
  assert.equal(await evaluate(el('edit-status') + '.textContent'), '');
  assert.equal(await evaluate(el('board') + '.textContent.includes("musepi2")'), true);
  await record('06-stale-save-after-board-switch');

  await click('close');
  await frames();
  mock.denyRead = true;
  await evaluate(element('#b-board-tests') + '.click()');
  await until(() => evaluate(el('status') + '.textContent.includes("主访问凭证")'), 'catalogue access denied');
  assert.equal(await evaluate(el('new-case') + '.disabled'), true);
  assert.equal(await visible('case-form'), false);
  await click('new-case');
  assert.equal(await visible('case-form'), false);
  assert.equal(mock.posts.length, 5);
  assert.deepEqual(posts.filter(p => p === '/api/task-start' || p === '/api/session-send'), []);
  await record('07-catalogue-denied');
  fs.writeFileSync(path.join(out, 'case-editor-receipt.json'), JSON.stringify({
    browser:(await rpc('Browser.getVersion')).product, catalogueReads:mock.reads, cataloguePosts:mock.posts,
    taskStarts:0, serialWrites:0, cases:receipts,
  }, null, 2) + '\n');
  console.log('Passed the Shell case editor catalogue, revision, permissions and late-reply checks.');
}

module.exports = {fixture, run};
