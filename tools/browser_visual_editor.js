'use strict';
const assert = require('node:assert/strict');

module.exports = async function visualEditor({evaluate, rpc, until, boardKey, saveScreenshot}) {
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
  await evaluate(`visualNode('create').click();document.getElementById('case-start-ai').click()`);
  assert.ok(await evaluate(`document.activeElement === editorField('title') && !editorField('description').checkVisibility()`));
  await evaluate(`visualNode('editor').querySelector('.case-draft-tools summary').click()`);
  assert.ok(await evaluate(`editorField('description').checkVisibility() && visualNode('draft').checkVisibility()`));
  assert.equal(await evaluate(`editorField('desktop_policy').value`), 'observe');
  await evaluate(`window.firstForm = visualNode('editor');
    writeField('description','第一份描述');
    visualNode('draft').click();
    visualNode('draft').click();`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 1 && visualNode('draft').disabled &&
    visualNode('editor').getAttribute('aria-busy') === 'true' && !visualNode('cancel').disabled`));
  await evaluate(`visualNode('cancel').click(); visualNode('create').click();document.getElementById('case-start-ai').click();
    visualNode('editor').querySelector('.case-draft-tools summary').click();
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

  await evaluate(`visualNode('create').click();document.getElementById('case-start-ai').click(); visualNode('editor').querySelector('.case-draft-tools summary').click();
    writeField('description','切换前的描述'); visualNode('draft').click();
    document.getElementById('board-tests-local-tab').click(); visualNode('tab').click(); visualNode('create').click();document.getElementById('case-start-ai').click();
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

  await evaluate(`window.rowsInEditor = () => [...visualNode('editor').querySelectorAll('.case-pair-row')];
    window.pairAction = (index, title) => rowsInEditor()[index].querySelector('[aria-label="' + title + '第 ' + (index+1) + ' 步"]').click();
    window.readPairs = () => rowsInEditor().map(row => [...row.querySelectorAll('textarea')].map(field => field.value));
    visualNode('create').click();document.getElementById('case-start-ai').click(); writeField('title','图形操作'); writeField('steps','启动应用'); writeField('assertion','出现窗口');
    visualNode('add-step').click()`);
  assert.ok(await evaluate(`document.activeElement === editorField('steps-2') && visualNode('draft').disabled &&
    editorField('description').disabled && !visualNode('editor').querySelector('.case-draft-tools').checkVisibility()`),
    'multi-step editing keeps AI drafting closed and prevents overwriting steps');
  await evaluate(`visualNode('draft').click(); writeField('steps-2','选择画笔'); writeField('assertion-2','  ');
    visualNode('editor').requestSubmit()`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 6 &&
    visualNode('editor-status').textContent.includes('第 2 步')`));
  await evaluate(`writeField('assertion-2','画笔已选中'); visualNode('add-step').click();
    writeField('steps-3','插入说明'); writeField('assertion-3','说明可见');
    pairAction(2,'上移'); pairAction(0,'下移')`);
  assert.deepEqual(await evaluate('readPairs()'), [['插入说明','说明可见'],['启动应用','出现窗口'],['选择画笔','画笔已选中']]);
  if (saveScreenshot) await saveScreenshot('visual-editor.png');
  await evaluate(`pairAction(0,'删除'); visualNode('editor').requestSubmit(); visualNode('editor').requestSubmit()`);
  const pairs = [{command:'启动应用',expected:'出现窗口'},{command:'选择画笔',expected:'画笔已选中'}];
  assert.equal(await evaluate('visualEditorFixture.requests.length'),7);
  assert.deepEqual(await evaluate(`(({client_id,...body}) => body)(visualEditorFixture.requests.at(-1))`),
    {action:'save',title:'图形操作',step_pairs:pairs,desktop:'observe',input_limits:null});
  assert.ok(await evaluate(`visualNode('add-step').disabled && rowsInEditor().every(row =>
    [...row.querySelectorAll('button,textarea')].every(field=>field.disabled))`));
  await evaluate(`visualEditorFixture.replies[6]({id:'paired',title:'图形操作',custom:true,version:4,session:'desktop',
    desktop:'interact',input_limits:{click_desktop:3},step_pairs:visualEditorFixture.requests[6].step_pairs,
    steps:'1. 启动应用\\n2. 选择画笔',assertion:'1. 出现窗口\\n2. 画笔已选中'})`);
  await until(() => evaluate(`!visualNode('editor') && visualNode('case').value === 'paired'`), 'paired definition saved');
  if (saveScreenshot) await saveScreenshot('visual-definition.png');
  await checkCaseLayout({evaluate,rpc,saveScreenshot});
  await evaluate(`visualNode('edit').click(); pairAction(1,'上移'); visualNode('editor').requestSubmit()`);
  assert.deepEqual(await evaluate(`(({client_id,...body}) => body)(visualEditorFixture.requests.at(-1))`),
    {action:'save',title:'图形操作',case_id:'paired',version:4,step_pairs:[pairs[1],pairs[0]],
      desktop:'interact',input_limits:{click_desktop:3}});
  await evaluate(`visualEditorFixture.replies[7]({error:'版本已变化'},409)`);
  await until(() => evaluate(`visualNode('editor-status').textContent === '版本已变化'`), 'paired edit conflict');
  assert.deepEqual(await evaluate('readPairs()'), [['选择画笔','画笔已选中'],['启动应用','出现窗口']]);
  await evaluate(`pairAction(0,'删除'); writeField('steps','1. 选择工具\\n2. 使用工具'); visualNode('editor').requestSubmit()`);
  assert.deepEqual(await evaluate(`(({client_id,...body}) => body)(visualEditorFixture.requests.at(-1))`),
    {action:'save',title:'图形操作',case_id:'paired',version:4,steps:'1. 选择工具\n2. 使用工具',
      assertion:'出现窗口',desktop:'interact',input_limits:{click_desktop:3}});
  await evaluate(`visualEditorFixture.replies[8]({...visualEditorFixture.requests[8],id:'paired',custom:true,version:5,session:'desktop'})`);
  await until(() => evaluate(`!visualNode('editor') && visualNode('case').value === 'paired'`), 'single pair revision');
  await evaluate(`visualNode('edit').click()`);
  assert.deepEqual(await evaluate('readPairs()'), [['1. 选择工具\n2. 使用工具','出现窗口']], 'never split numbered legacy text');
  await evaluate(`visualNode('add-step').click(); writeField('steps','😀'.repeat(1993));
    writeField('steps-2','a'); writeField('assertion-2','b'); visualNode('editor').requestSubmit()`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 9 &&
    visualNode('editor-status').textContent.includes('执行步骤总长')`));
  await evaluate(`writeField('steps','😀'.repeat(1992)); writeField('assertion','字'.repeat(1993)); visualNode('editor').requestSubmit()`);
  assert.ok(await evaluate(`visualEditorFixture.requests.length === 9 &&
    visualNode('editor-status').textContent.includes('预期结果总长')`));
  await evaluate(`writeField('assertion','字'.repeat(1992)); visualNode('editor').requestSubmit()`);
  assert.equal(await evaluate('visualEditorFixture.requests.length'),10, 'numbered text exactly 2000 code points fits');
  await evaluate(`visualEditorFixture.replies[9]({error:'保存失败'},409)`);
  await until(() => evaluate(`!visualNode('add-step').disabled`), 'resume after rejected save');
  await evaluate(`for (let i=0;i<16;i++) visualNode('add-step').click()`);
  assert.ok(await evaluate(`visualNode('add-step').disabled && rowsInEditor().length === 16`));
  return {lazy_module_retry:true, stale_board_open_discarded:true,
    draft_cancel_and_stale_result:true, permission_and_revision_shape:true, save_conflict_recovery:true,
    duplicate_submission_prevented:true, builtin_copy_and_catalog_refresh:true, stale_tab_result_ignored:true,
    completed_save_refreshes_without_resetting_selection:true, paired_reorder_and_save:true,
    paired_conflict_and_legacy_roundtrip:true, paired_budget_and_count:true, paired_desktop_and_narrow_layout:true};
};

async function checkCaseLayout({evaluate,rpc,saveScreenshot}) {
  assert.ok(await evaluate(`visualNode('items').querySelector('[aria-current=true] strong').textContent === visualNode('launch').querySelector('h3').textContent`),
    'saving selects the new row and displays the same definition');
  const metrics = (width,height) => rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:width<500});
  for (const [width,height] of [[1366,768],[880,700],[390,844],[320,740]]) {
    await metrics(width,height);
    const layout = await evaluate(`(() => {
      const root = visualNode('tab').closest('dialog'), panel=visualNode('definition').closest('.case-work');
      const step=visualNode('definition').querySelector('.case-steps li');
      const a=step.querySelector('.case-step-command').getBoundingClientRect();
      const b=step.querySelector('.case-step-result').getBoundingClientRect();
      return {
        overflow:[root, panel, root.querySelector('.board-tests-body'), document.getElementById('board-tests-visual')].some(el=>el.scrollWidth>el.clientWidth+1),
        wide:b.left>a.left && a.top===b.top,
        stacked:b.top>=a.bottom-1 && Math.abs(a.left-b.left)<1,
        list:visualNode('items').checkVisibility(), compact:visualNode('case').checkVisibility(),
        action:visualNode('run').checkVisibility() && visualNode('run').getBoundingClientRect().right<=innerWidth
      }
    })()`);
    assert.deepEqual(layout,{overflow:false,wide:width>900,stacked:width<=900,list:width>760,compact:width<=760,action:true},
      'step columns, compact selector and action layout at ' + width + 'px ' + JSON.stringify(layout));
    if (saveScreenshot) await saveScreenshot('case-steps-' + width + '.png');
  }
  await metrics(1440,960);
}
