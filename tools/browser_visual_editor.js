'use strict';
const assert = require('node:assert/strict');

module.exports = async function visualEditor({evaluate, rpc, until, boardKey}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    localStorage.setItem('decklab-language', 'zh-CN');
    const fetch = window.fetch.bind(window);
    const builtIn = {id:'SCREEN', title:'内置桌面检查', steps:'查看桌面', assertion:'显示正常',
      session:'desktop', desktop:'observe'};
    let custom = {id:'custom-screen', title:'已保存检查', steps:'打开浏览器', assertion:'页面可加载',
      custom:true, version:1, session:'desktop', desktop:'interact', input_limits:{click_desktop:1}};
    const fixture = window.visualEditorFixture = {requests:[], replies:[]};
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (url.pathname === '/api/visual-case-catalog') return Promise.resolve(Response.json({
        revision:String(custom.version), cases:[builtIn, custom]}));
      if (url.pathname !== '/api/visual-case-definition') return fetch(input, options);
      const body = JSON.parse(options.body);
      fixture.requests.push(body);
      return new Promise(resolve => { fixture.replies.push((data, status = 200) => {
        if (body.action === 'save' && status === 200) custom = data;
        resolve(Response.json(data, {status}));
      }); });
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.caseLibraryLoads = () => performance.getEntriesByType('resource')
    .filter(entry => new URL(entry.name).pathname === '/static/board-tests.js')
    .map(entry => new URL(entry.name).search)`);
  assert.deepEqual(await evaluate('caseLibraryLoads()'), []);
  await rpc('Network.enable');
  await rpc('Network.setBlockedURLs', {urls:['*/static/board-tests.js']});
  await evaluate(`document.querySelector(${JSON.stringify(board)}).click(); document.querySelector('#b-board-tests').click();`);
  try {
    await until(() => evaluate("document.querySelector('#d-status').textContent.includes('无法加载用例库')"), 'case library load failure');
  } finally {
    await rpc('Network.setBlockedURLs', {urls:[]});
  }
  await evaluate(`
    document.querySelector('#b-board-tests').click(); document.querySelector('#b-board-tests').click();
    document.querySelector('[data-key="demo-k1"]').click();
  `);
  await until(() => evaluate("caseLibraryLoads().includes('?retry=1')"), 'case library module retry');
  assert.ok(await evaluate(`!window.DeckLabBoardTests && !document.getElementById('board-tests-dialog').open &&
    caseLibraryLoads().filter(query => query === '?retry=1').length === 1`));
  await evaluate(`window.visualNode = name => document.getElementById('board-tests-visual-' + name);
    window.visualChoose = value => {
      const picker = visualNode('case');
      picker.value = value;
      picker.dispatchEvent(new Event('change', {bubbles:true}));
    };
    window.editorField = name => visualNode('editor').elements.namedItem(name);
    window.writeField = (name, text) => {
      const field = editorField(name);
      field.value = text;
      field.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText'}));
    };
    document.querySelector(${JSON.stringify(board)}).click();
    document.querySelector('#b-board-tests').click();`);
  await until(() => evaluate("document.getElementById('board-tests-dialog').open"), 'open the original board after retry');
  await evaluate("visualNode('tab').click()");
  await until(() => evaluate(`Boolean(visualNode('case').querySelector('option[value="custom-screen"]'))`), 'visual catalog');
  await evaluate(`visualNode('create').click()`);
  assert.ok(await evaluate(`document.activeElement === editorField('description')`));
  assert.equal(await evaluate(`editorField('desktop_policy').value`), 'observe');
  await evaluate(`window.firstForm = visualNode('editor');
    writeField('description','第一份描述');
    visualNode('draft').click();
    visualNode('draft').click();`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 1 && visualNode('draft').disabled &&
    visualNode('editor').getAttribute('aria-busy') === 'true' && !visualNode('cancel').disabled`));
  await evaluate(`visualNode('cancel').click(); visualNode('create').click();
    writeField('description','第二份描述'); visualNode('draft').click();`);
  assert.ok(await evaluate(`visualNode('editor') !== firstForm && visualEditorFixture.requests.length === 2`));
  await evaluate(`visualEditorFixture.replies[0]({title:'过期草稿',steps:'旧步骤',assertion:'旧判据'});`);
  assert.ok(await evaluate(`editorField('description').value === '第二份描述' && !editorField('title').value &&
    visualNode('draft').disabled && visualNode('editor-status').textContent.includes('正在生成')`));
  await evaluate(`visualEditorFixture.replies[1]({title:'新草稿',steps:'新步骤',assertion:'新判据'});`);
  await until(() => evaluate(`editorField('title').value === '新草稿' && !visualNode('draft').disabled`), 'current model draft');
  assert.deepEqual(await evaluate(`visualEditorFixture.requests.slice(0, 2).map(({action, description,current}) =>
    ({action,description,current}))`), ['第一份描述','第二份描述'].map(description =>
    ({action:'draft',description,current:{title:'',steps:'',assertion:''}})));

  await evaluate(`visualNode('cancel').click(); visualChoose('custom-screen'); visualNode('definition').open = true;
    visualNode('edit').click();`);
  assert.equal(await evaluate(`editorField('title').value`),'已保存检查');
  assert.equal(await evaluate(`visualNode('input-policy').textContent`), '按类型限次 · 鼠标点击 × 1');
  await evaluate(`DeckLabI18n.setLocale('en');`);
  await until(() => evaluate(`visualNode('input-policy').textContent.includes('Mouse clicks × 1')`), 'localized input limit');
  await evaluate(`DeckLabI18n.setLocale('zh-CN');`);
  assert.ok(await evaluate(`editorField('desktop_policy').value === 'limited' && editorField('click_desktop').value === '1'`));
  await evaluate(`writeField('click_desktop',''); visualNode('editor').requestSubmit();`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 2 &&
    visualNode('editor-status').textContent.includes('至少一项')`));
  await evaluate(`writeField('click_desktop','2'); writeField('press_desktop_key','1'); writeField('title','修改检查');
    visualNode('editor').requestSubmit(); visualNode('editor').requestSubmit();`);
  assert.ok(await evaluate(`visualNode('create').disabled && visualNode('edit').disabled && visualNode('cancel').disabled &&
    visualEditorFixture.requests.length === 3`));
  assert.deepEqual(await evaluate(`(({client_id, ...body}) => body)(visualEditorFixture.requests.at(-1))`),
    {action:'save',title:'修改检查',steps:'打开浏览器',assertion:'页面可加载',case_id:'custom-screen',version:1,
      desktop:'interact',input_limits:{click_desktop:2,press_desktop_key:1}});
  await evaluate(`visualEditorFixture.replies[2]({error:'用例已被更新'},409);`);
  await until(() => evaluate(`visualNode('editor-status').textContent === '用例已被更新' && !visualNode('create').disabled`), 'revision conflict');
  assert.equal(await evaluate(`editorField('title').value`),'修改检查');

  await evaluate(`visualNode('cancel').click(); visualChoose('SCREEN'); visualNode('edit').click();
    writeField('title','桌面检查副本'); visualNode('editor').requestSubmit();`);
  assert.deepEqual(await evaluate(`(({client_id, ...body}) => body)(visualEditorFixture.requests.at(-1))`),
    {action:'save',title:'桌面检查副本',steps:'查看桌面',assertion:'显示正常',desktop:'observe',input_limits:null});
  await evaluate(`visualEditorFixture.replies[3]({id:'copy-screen',title:'桌面检查副本',steps:'查看桌面',assertion:'显示正常',
    custom:true, version:2, session:'desktop', desktop:'observe', input_limits:null});`);
  await until(() => evaluate(`!visualNode('editor') && visualNode('case').value === 'copy-screen' &&
    visualNode('definition').open && visualNode('steps').textContent === '查看桌面' &&
    visualNode('input-policy').textContent === '仅观察画面'`), 'saved observation-only copy selected in refreshed catalog');

  await evaluate(`visualNode('create').click(); writeField('description','切换前的描述'); visualNode('draft').click();
    document.getElementById('board-tests-local-tab').click(); visualNode('tab').click(); visualNode('create').click();
    visualEditorFixture.replies[4]({title:'不应出现',steps:'旧步骤',assertion:'旧判据'});`);
  assert.ok(await evaluate(`!editorField('description').value && !editorField('title').value &&
    !visualNode('editor-status').textContent`));
  await evaluate(`writeField('title','后台保存'); writeField('steps','检查窗口'); writeField('assertion','窗口出现');
    visualNode('editor').requestSubmit(); document.getElementById('board-tests-local-tab').click();
    visualNode('tab').click(); visualChoose('SCREEN');`);
  assert.ok(await evaluate(`!visualNode('editor') && visualNode('create').disabled`));
  await evaluate(`visualEditorFixture.replies[5]({id:'saved-late', title:'后台保存',steps:'检查窗口',assertion:'窗口出现',
    custom:true, version:3,session:'desktop', desktop:'observe'});`);
  await until(() => evaluate(`visualNode('case').querySelector('option[value="saved-late"]') &&
    !visualNode('create').disabled`), 'submitted save appears after switching views');
  assert.equal(await evaluate(`visualNode('case').value`), 'SCREEN');
  return {lazy_module_retry:true, stale_board_open_discarded:true,
    draft_cancel_and_stale_result:true, permission_and_revision_shape:true, save_conflict_recovery:true,
    duplicate_submission_prevented:true, builtin_copy_and_catalog_refresh:true, stale_tab_result_ignored:true,
    completed_save_refreshes_without_resetting_selection:true};
};
