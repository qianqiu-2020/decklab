'use strict';
const assert = require('node:assert/strict');

module.exports = async function visualHistory({evaluate, rpc, until, boardKey, serial, connection, saveScreenshot}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    const now = Math.floor(Date.now() / 1000);
    const screen = {id:'SCREEN',title:'图形画面检查',session:'desktop',steps:'采集截图',assertion:'桌面正常'};
    const sample = (run_id,title) => ({run_id,title,state:'completed',created:now,completed:1,total:1,verdicts:{PASS:1}});
    const latestArchive = sample('archive-one','已归档的一组用例');
    const olderArchive = sample('archive-two','更早的一组用例');
    const result = {id:screen.id, answer:'该轮已归档', verdict:'PASS', turn_id:'saved-agent-turn',
      screenshot:{id:'original-final'}, input_observations:[{frame:{id:'original-input'}}],
      desktop_connection:{provider:'vnc',transport:'usb'}};
    const fixture = window.visualHistoryFixture = {starts:[], history:[], replays:[], replaySignals:[], frames:[], liveReads:0, complete:false};
    const frame = {id:'archive-frame', width:800, height:240};
    const restore = {requested:{x:272,y:112,end_x:525,end_y:112},actual:{x:272,y:112,end_x:534,end_y:112}};
    const pair = {previous:{index:7,replay_frame:'play-1'},current:{index:9,replay_frame:'play-2'}};
    const music = {previous:{index:2, step:0, at:1000, replay_frame:'song-1'},
      current:{index:4, step:1, at:10000, replay_frame:'song-2'}, same_image:false};
    let liveID;
    const observed = () => ({run_id:liveID, state:fixture.complete ? 'completed' : 'running',
      stage:'desktop', cases:[screen], current_case:fixture.complete ? undefined : screen.id,
      results:fixture.complete ? [{id:screen.id,answer:'本次图形执行已结束',verdict:'PASS',
        turn_id:'video-turn',video_comparison:{...pair, previous_ms:0,current_ms:1200,reported:true}}] : []});
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (url.pathname === '/api/visual-case-catalog')
        return Promise.resolve(fixture.catalogueOffline ? Response.json({error:'目录暂不可用'},{status:503})
          : Response.json({revision:'fixture-catalogue',cases:[screen]}));
      if (url.pathname === '/api/visual-case-replay') {
        const query = Object.fromEntries(url.searchParams);
        if (query.frame_id || query.recorded === '1') {
          fixture.frames.push(query);
          const canvas = document.createElement('canvas');
          Object.assign(canvas,{width:frame.width,height:frame.height});
          canvas.getContext('2d').fillRect(0,0,frame.width,frame.height);
          return new Promise(resolve => canvas.toBlob(blob => resolve(new Response(blob,{headers:{'Content-Type':'image/png'}}))));
        }
        if (query.run_id === 'archive-one' && query.case_id === 'TX-4951-1') {
          const model = {tool:'call_model',phase:'tool-end',ok:true};
          const capture = ref => ({...ref,tool:'capture_desktop',phase:'tool-end',ok:true,frame:{...frame,id:ref.replay_frame}});
          const first = capture(music.previous), second = capture(music.current);
          return Promise.resolve(Response.json({run_state:'completed', frames:{'song-1':first.frame,'song-2':second.frame},
            steps:[model, first, model, second, {...model,music_comparison:music}]}));
        }
        if (query.run_id === 'archive-two') {
          return Promise.resolve(Response.json({run_state:'completed', frames:{[frame.id]:frame},steps:[
            {tool:'capture_desktop',phase:'tool-end',ok:true,frame},
            {tool:'drag_desktop',phase:'tool-end',ok:true,frame_id:frame.id,outcome:'acknowledged',
              input_index:9,requested_input:restore.requested,input:restore.actual},
          ]}));
        }
        if (query.run_id === liveID && fixture.complete) {
          const frames = {'play-1':{...frame,id:'play-1'},'play-2':{...frame,id:'play-2'}};
          const model = {tool:'call_model',phase:'tool-end',ok:true};
          return Promise.resolve(Response.json({run_state:'completed', frames, steps:[
            ...Array(6).fill(model), {tool:'capture_desktop',phase:'tool-end',ok:true,frame:frames['play-1']}, model,
            {tool:'capture_desktop',phase:'tool-end',ok:true,frame:frames['play-2']}, {...model,video_comparison:pair},
          ]}));
        }
        fixture.replays.push(query);
        fixture.replaySignals.push(options?.signal);
        return new Promise(resolve => fixture.finishReplay = (error = '') => resolve(error
          ? Response.json({error}, {status:503})
          : Response.json({run_state:'completed', steps:[{tool:'capture_desktop',phase:'tool-end',ok:true,frame}],
            frames:{[frame.id]:frame}})));
      }
      if (url.pathname !== '/api/visual-case-run') return fetch(input, options);
      if (options?.method === 'POST') {
        const body = JSON.parse(options.body);
        fixture.starts.push(body);
        liveID = body.run_id;
        return Promise.resolve(Response.json(observed()));
      }
      if (url.searchParams.has('serial')) {
        const query = Object.fromEntries(url.searchParams);
        fixture.history.push(query);
        if (!query.before) return Promise.resolve(Response.json({runs:[latestArchive],next:'page-2'}));
        if (query.before === 'page-2') return new Promise(resolve => {
          fixture.finishPage = (stale = false) => resolve(Response.json(stale
            ? {runs:[sample('stale','不应出现的旧页')],next:''}
            : {runs:[latestArchive,olderArchive],next:'page-3'}));
        });
        return Promise.resolve(Response.json({runs:[],next:''}));
      }
      const id = url.searchParams.get('run_id');
      if (id === liveID) {
        fixture.liveReads++;
        if (fixture.holdNextRead) {
          fixture.holdNextRead = false;
          fixture.obsoleteSignal = options?.signal;
          return new Promise(resolve => fixture.finishObsoleteRead = () => resolve(Response.json({...observed(),
            state:'completed', results:[{id:screen.id,answer:'不应显示的过期进度',verdict:'PASS'}]})));
        }
        return Promise.resolve(Response.json(observed()));
      }
      if (id === 'archive-one' && !fixture.archiveAttempted) {
        fixture.archiveAttempted = true;
        return Promise.resolve(Response.json({error:'模拟读取失败'},{status:503}));
      }
      if (fixture.music && id === 'archive-one') {
        const mode = fixture.music;
        const report = {...music,reported:true,previous_ms:0,current_ms:9000,player:'target-and-pause-in-both'};
        const scenarios = {playing:report, same:{...report,current_ms:0,same_image:true},
          unclear:{...report,player:'unclear',current_ms:undefined}, other:{...report,player:'other',current_ms:65000},
          fractional:{...report,current_ms:5999},
          incomplete:{...report,current:undefined}, pending:{...report,reported:false}, legacy:undefined};
        const item = {...screen,id:'TX-4951-1',title:mode==='playing'?'播放测试音轨':'音乐播放 · '+mode,
          assertion:'GNOME 音乐播放指定曲目，已播放时长增加。'};
        return Promise.resolve(Response.json({run_id:id,state:'completed',cases:[item],results:[{
          id:item.id,verdict:mode==='playing'?'PASS':'INCONCLUSIVE',turn_id:'song-turn',music_comparison:scenarios[mode]}]}));
      }
      if (fixture.pinyin && id === 'archive-one') {
        const mode = fixture.pinyin;
        const visual_sha256 = '500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a';
        const cases = [{id:'GUI-25',title:'专用账号登录',session:'login',login_action:'sign-in'},
          ...Array.from({length:10},(_,i)=>({...screen,id:'TX-4931-'+(i+1),title:mode+' · 步骤 '+(i+1)}))];
        const results = cases.map(({id},i)=>({id,verdict:'PASS',
          ...(i && mode!=='legacy' && !(mode==='missing' && i===5) && {pinyin_input_confirmed:true})}));
        if (mode==='reversed') [results[2],results[3]] = [results[3],results[2]];
        return Promise.resolve(Response.json({run_id:id,state:'completed',stage:'team-login-desktop',
          case_id:'TX-4931',case_code:mode==='conflict'?'OTHER':undefined,team_verdict:'PASS',visual_sha256,cases,results,
          team_case:{code:'OS_DEBIAN_FCITX_0001',steps:cases.slice(1)},
          ...(mode!=='legacy' && {pinyin_input_confirmed:mode!=='denied'})}));
      }
      if (fixture.interrupted && id === 'archive-one') return Promise.resolve(Response.json({
        run_id:id,state:'interrupted',cases:[screen],current_case:screen.id,results:[],error:'服务重启，核对原占用',
      }));
      const saved = id === 'archive-one' ? {...result, screenshot:true, input_observations:[{image:'SCREEN-before-1.png'}]}
        : {...result, verdict:'INCONCLUSIVE',
          input_observations:[1,2,8,9].map(input_index => ({input_index,frame:{id:'volume-' + input_index}})),
          volume_comparison:{initial_x:515, lower_x:261, current_x:509, restored:false,
            initial_before_input:3, before_input:4, restore_drag:restore}};
      const original = {...screen,step_pairs:[{command:'查看窗口',expected:'已打开'},{command:'核对标题',expected:'原始标题'}]};
      return Promise.resolve(Response.json({run_id:id,state:'completed',cases:[original],results:[saved],lease_released:true}));
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.visualNode = name => document.getElementById('board-tests-visual-' + name);
    document.querySelector(${JSON.stringify(board)}).click(); document.getElementById('b-board-tests').click();`);
  await until(() => evaluate(`Boolean(visualNode('tab'))`), 'case library');
  const library = () => evaluate(`['local','team','visual'].map(source => {
    const tab = document.getElementById('board-tests-' + source + '-tab');
    const panel = document.getElementById('board-tests-' + source);
    return [tab.getAttribute('aria-pressed'), tab.getAttribute('aria-controls'), panel.hidden];
  })`);
  const sourceState = active => ['local','team','visual']
    .map(source => [String(source === active || active==='visual' && source==='local'), 'board-tests-' + source, source !== active]);
  assert.deepEqual(await library(),sourceState('local'));
  assert.ok(await evaluate(`document.getElementById('board-tests-board').textContent.includes(${JSON.stringify(serial)})`));
  await evaluate(`window.useCasePanels = ['local','team','visual'].map(source =>
      document.getElementById('board-tests-' + source));
    window.visualLaunchHost = visualNode('launch'); document.getElementById('board-tests-team-tab').click()`);
  assert.deepEqual(await library(),sourceState('team'));
  assert.equal(await evaluate(`document.getElementById('titanx-setup-open').hidden`),false);
  await evaluate(`document.getElementById('board-tests-local-tab').click(); visualNode('tab').focus();`);
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r',unmodifiedText:'\r'});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
  assert.deepEqual(await library(),sourceState('visual'));
  assert.ok(await evaluate(`document.activeElement === visualNode('tab') && visualLaunchHost === visualNode('launch') &&
    document.getElementById('titanx-setup-open').hidden`));
  await until(() => evaluate(`visualNode('run') && !visualNode('run').disabled`), 'ready for visual run');
  await evaluate(`visualNode('run').click(); visualNode('run').click(); visualNode('history').click();`);
  await until(() => evaluate(`visualNode('results').textContent.includes('运行中') &&
    visualNode('history-list').textContent.includes('已归档的一组用例')`), 'live run plus existing archives');
  const starts = await evaluate(`visualHistoryFixture.starts.map(({key,serial,connection_id,revision,stage,run_id}) =>
    [key,serial,connection_id,revision,stage,run_id])`);
  assert.equal(starts.length, 1);
  assert.deepEqual(starts[0].slice(0,-1), [boardKey,serial,connection,'fixture-catalogue','desktop']);
  const liveID = starts[0].at(-1);

  await evaluate('visualHistoryFixture.holdNextRead = true');
  await until(() => evaluate('!!visualHistoryFixture.finishObsoleteRead'), 'hold one live progress read');
  await evaluate(`window.readsBefore = visualHistoryFixture.liveReads;
    document.getElementById('board-tests-local-tab').click();
    visualHistoryFixture.catalogueOffline = true; visualNode('tab').click(); visualNode('history').click();`);
  await until(() => evaluate('visualHistoryFixture.liveReads > readsBefore'), 'resume the same run while its catalogue is unavailable');
  assert.equal(await evaluate('visualHistoryFixture.obsoleteSignal?.aborted'), true);
  await evaluate('visualHistoryFixture.finishObsoleteRead(); new Promise(requestAnimationFrame)');
  assert.ok(await evaluate(`visualNode('run').disabled && visualNode('results').textContent.includes('运行中') &&
    !visualNode('results').textContent.includes('不应显示的过期进度')`));
  await evaluate('visualHistoryFixture.catalogueOffline = false');

  await evaluate(`visualNode('history-list').querySelector('button').click();`);
  await until(() => evaluate(`visualNode('status').textContent.includes('模拟读取失败')`), 'failed history receipt');
  await evaluate(`visualNode('history-list').querySelector('button').click();`);
  await until(() => evaluate(`visualNode('results').textContent.includes('该轮已归档')`), 'retried archive selected');
  assert.ok(await evaluate(`visualNode('results').querySelectorAll('.case-steps li').length === 2 &&
    visualNode('results').textContent.includes('原始标题') && !visualNode('results').textContent.includes('桌面正常')`),
    'a historical result displays the submitted actions and expectations, not the current catalogue');
  assert.equal(await evaluate(`visualNode('run').disabled`), true, 'examining an archive cannot enable a second board run');
  assert.ok(await evaluate(`visualNode('history-list').querySelector('[aria-current="true"]') &&
    visualNode('history-live').checkVisibility()`));
  const screenshots = await evaluate(`[...visualNode('results').querySelectorAll('a')].map(a => {
    const url = new URL(a.href);
    return [a.textContent,url.pathname,Object.fromEntries(url.searchParams)];
  })`);
  const archivedPng = {run_id:'archive-one', case_id:'SCREEN', recorded:'1', format:'png'};
  assert.deepEqual(screenshots, [
    ['最终截图','/api/visual-case-replay',archivedPng],
    ['输入前截图 1','/api/visual-case-replay',{...archivedPng,before:'1'}],
  ]);
  await evaluate(`window.archivedCase = visualNode('results').querySelector('details'); archivedCase.open = true;
    window.readsBefore = visualHistoryFixture.liveReads;`);
  await until(() => evaluate(`visualHistoryFixture.liveReads > readsBefore`), 'latest run remains observed while an archive is displayed');
  assert.ok(await evaluate(`archivedCase === visualNode('results').querySelector('details') && archivedCase.open &&
    visualNode('copy-run').value === 'archive-one'`));

  await evaluate(`visualNode('history-more').click(); visualNode('history-more').click();`);
  assert.equal(await evaluate(`visualHistoryFixture.history.filter(item=>item.before === 'page-2').length`), 1);
  await evaluate(`visualNode('history').click()`);
  assert.ok(await evaluate(`!visualNode('results').checkVisibility() && !visualNode('copy-run').checkVisibility() &&
    visualNode('run').checkVisibility() && visualNode('run').disabled`), 'returning to the case keeps the archived receipt in history');
  await evaluate(`visualNode('history').click(); visualHistoryFixture.finishPage(true);`);
  assert.ok(await evaluate(`archivedCase.checkVisibility() && archivedCase.open`), 'returning to history restores the expanded result');
  await until(() => evaluate(`visualNode('history-list').querySelectorAll('li').length === 1 && !visualNode('history-more').disabled`),
    'reopened history ignores previous request');
  assert.ok(await evaluate(`!visualNode('history-list').textContent.includes('不应出现的旧页')`));
  await evaluate(`visualNode('history-more').click(); visualHistoryFixture.finishPage();`);
  await until(() => evaluate(`visualNode('history-list').querySelectorAll('li').length === 2`), 'append older unique history entries');
  await evaluate(`visualNode('history-more').click();`);
  await until(() => evaluate(`visualNode('history-more').hidden`), 'pagination reached the end');
  assert.deepEqual(await evaluate(`[...visualNode('history-list').querySelectorAll('button')].map(button=>button.textContent)`),
    ['已归档的一组用例','更早的一组用例']);
  assert.ok(await evaluate(`!visualNode('history-status').textContent.includes('没有图形用例执行记录')`));

  await evaluate(`window.archiveReplayButton = visualNode('results').querySelector('button');
    archiveReplayButton.focus(); archiveReplayButton.click(); archiveReplayButton.click();`);
  await until(() => evaluate(`archiveReplayButton.getAttribute('aria-disabled') === 'true' &&
    archivedCase.querySelector('[role=status]').textContent === '正在读取图形回放…'`), 'pending replay beside the original evidence');
  assert.equal(await evaluate(`visualHistoryFixture.replays.length`),1, 'repeated clicks request only one manifest');
  assert.ok(await evaluate(`document.activeElement === archiveReplayButton && archivedCase.open`));
  await evaluate(`document.getElementById('board-tests-local-tab').click(); visualNode('tab').click(); visualNode('history').click();`);
  assert.deepEqual(await library(),sourceState('visual'));
  assert.ok(await evaluate(`['local','team','visual'].every((source, index) =>
    useCasePanels[index] === document.getElementById('board-tests-' + source)) &&
    archivedCase === visualNode('results').querySelector('details') && archivedCase.open`));
  await evaluate(`visualHistoryFixture.finishReplay(); new Promise(requestAnimationFrame)`);
  assert.ok(await evaluate(`visualHistoryFixture.replaySignals[0].aborted &&
    archiveReplayButton.getAttribute('aria-disabled') === null`));
  assert.equal(await evaluate(`document.getElementById('device-agent-replay').open`),false, 'a departed tab cannot reopen a dialog');
  assert.equal(await evaluate(`visualHistoryFixture.frames.length`),0);
  await evaluate(`archiveReplayButton.focus(); archiveReplayButton.click(); visualHistoryFixture.finishReplay('模拟回放失败');
    window.readsBefore = visualHistoryFixture.liveReads;`);
  await until(() => evaluate(`visualHistoryFixture.liveReads > readsBefore &&
    archivedCase.querySelector('[role=status]').textContent === '模拟回放失败'`), 'replay error persists through polling of the other live run');
  assert.ok(await evaluate(`document.activeElement === archiveReplayButton && archivedCase.open &&
    archiveReplayButton.getAttribute('aria-disabled') === null && !visualNode('status').textContent.includes('模拟回放失败')`));
  await evaluate(`visualNode('results').querySelector('button').click(); visualHistoryFixture.finishReplay();`);
  await until(() => evaluate(`document.getElementById('device-agent-replay').open &&
    visualHistoryFixture.frames.length === 1`), 'explicitly reopen the original archive after switching tabs');
  assert.deepEqual(await evaluate(`visualHistoryFixture.replays`),
    Array(3).fill({run_id:'archive-one',case_id:'SCREEN'}));
  await evaluate(`document.querySelector('#device-agent-replay button[type="submit"]').click()`);

  // Switching tabs reloads page one. Load the older receipt again before opening it.
  await until(() => evaluate(`visualNode('history-list').querySelectorAll('li').length === 1 &&
    !visualNode('history-more').hidden && !visualNode('history-more').disabled`), 'first page after replay');
  await evaluate(`visualNode('history-more').click(); visualHistoryFixture.finishPage();`);
  await until(() => evaluate(`visualNode('history-list').querySelectorAll('li').length === 2`), 'older volume receipt');
  await evaluate(`visualNode('history-list').querySelectorAll('button')[1].click();`);
  await until(() => evaluate(`visualNode('copy-run').value === 'archive-two' &&
    visualNode('results').textContent.includes('未精确恢复')`), 'short volume return remains visible');
  const restore = await evaluate(`visualNode('results').textContent`);
  assert.match(restore, /第 9 次输入前为调低画面/);
  const observations = await evaluate(`[...visualNode('results').querySelectorAll('a')].slice(1).map(a =>
    [a.textContent, Object.fromEntries(new URL(a.href).searchParams)])`);
  assert.deepEqual(observations, [1,2,8,9].map(i => ['第 ' + i + ' 次输入前',
    {...archivedPng,run_id:'archive-two',frame_id:'volume-' + i}]));
  assert.match(restore, /请求拖动.*525, 112.*实际拖动.*534, 112/);
  await evaluate(`visualNode('results').querySelector('button').click();`);
  await until(() => evaluate(`document.getElementById('device-agent-replay').open &&
    /第 9 次输入.*请求拖动.*525, 112.*实际拖动.*534, 112/.test(document.getElementById('device-agent-replay-facts').textContent)`),
    'drag replay keeps the request and the actual coordinates');
  await evaluate(`document.querySelector('#device-agent-replay button[type="submit"]').click()`);
  await evaluate(`visualNode('history-list').querySelector('button').click();`);
  await until(() => evaluate(`visualNode('copy-run').value === 'archive-one' &&
    !visualNode('results').textContent.includes('实际拖动')`), 'old run has no new evidence');

  await evaluate(`visualHistoryFixture.complete = true;`);
  await until(() => evaluate(`!visualNode('run').disabled`), 'active run completes in the background');
  assert.equal(await evaluate(`visualNode('copy-run').value`), 'archive-one');
  await evaluate(`visualNode('history-live').click();`);
  await until(() => evaluate(`visualNode('copy-run').value === '${liveID}' &&
    visualNode('results').textContent.includes('本次图形执行已结束')`), 'jump back to latest run');
  const pair = await evaluate(`[...visualNode('results').querySelectorAll('a')].map(a =>
    [a.textContent, Object.fromEntries(new URL(a.href).searchParams)])`);
  assert.deepEqual(pair, [
    ['#7 · 0.000 s', {run_id:liveID, case_id:'SCREEN', frame_id:'play-1', format:'png'}],
    ['#9 · 1.200 s', {run_id:liveID, case_id:'SCREEN', frame_id:'play-2', format:'png'}],
  ]);
  await evaluate(`visualNode('results').querySelector('button').click();`);
  await until(() => evaluate(`document.getElementById('device-agent-replay').open &&
    !document.getElementById('device-agent-replay-next').disabled`), 'open playback comparison');
  await evaluate(`document.getElementById('device-agent-replay-next').click();`);
  await until(() => evaluate(`document.getElementById('device-agent-replay-event-list').textContent.includes('视频画面对照 #7 → #9')`),
    'playback comparison in the archived model request');
  await evaluate(`document.querySelector('#device-agent-replay button[type="submit"]').click()`);
  await evaluate(`visualHistoryFixture.interrupted = true; visualNode('history-list').querySelector('button').click();`);
  await until(() => evaluate(`visualNode('copy-run').value === 'archive-one' &&
    visualNode('status').textContent.includes('服务重启，核对原占用') &&
    visualNode('results').textContent.includes('执行中断') && !visualNode('run').disabled`),
    'interrupted archive keeps the original receipt and leaves no poll active');
  assert.equal(await evaluate(`visualHistoryFixture.starts.length`), 1);
  // Loading an archived receipt never depends on the current catalogue.
  for (const mode of ['complete','missing','reversed','denied','conflict','legacy']) {
    await evaluate(`visualHistoryFixture.pinyin='${mode}';visualNode('history-list').querySelector('button').click()`);
    await until(() => evaluate(`visualNode('results').textContent.includes('${mode} · 步骤 10')`),mode+' Pinyin archive');
    const status = await evaluate(`visualNode('status').textContent`);
    assert.match(status,/用例通过/);
    if (mode==='legacy') assert.doesNotMatch(status,/拼音输入/);
    else assert.ok(status.includes(mode==='complete'?'拼音输入已确认':'拼音输入未确认'),status);
    const count = await evaluate(`visualNode('results').textContent.split('拼音输入已确认').length-1`);
    assert.equal(count,mode==='legacy'?0:mode==='missing'?9:10);
  }
  const selectMusic = async mode => {
    await evaluate(`visualHistoryFixture.music='${mode}';visualNode('history-list').querySelector('button').click()`);
    const title = mode==='playing'?'播放测试音轨':'音乐播放 · '+mode;
    await until(() => evaluate(`visualNode('results').textContent.includes('${title}')`),mode+' music archive');
    return evaluate(`visualNode('results').textContent`);
  };
  assert.match(await selectMusic('playing'),/音乐播放对照.*原图 #2 · 0:00 → 原图 #4 · 0:09.*两张图均显示指定曲名和暂停按钮/);
  assert.deepEqual(await evaluate(`[...visualNode('results').querySelectorAll('a')].map(a =>
    [new URL(a.href).pathname,Object.fromEntries(new URL(a.href).searchParams)])`),
    ['song-1','song-2'].map(frame_id => ['/api/visual-case-replay',{run_id:'archive-one',case_id:'TX-4951-1',frame_id,format:'png'}]));
  await evaluate(`visualNode('results').querySelector('details').open = true`);
  for (const [width,height] of [[390,844],[1366,768]]) {
    await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:width<500});
    await evaluate(`visualNode('results').querySelector('a').scrollIntoView({block:'center'}); new Promise(requestAnimationFrame)`);
    assert.equal(await evaluate(`[...visualNode('results').querySelectorAll('a')].every(a =>
      a.checkVisibility() && a.getBoundingClientRect().height >= 28 &&
      a.getBoundingClientRect().right <= innerWidth && a.getBoundingClientRect().left >= 0)`),true);
    if (saveScreenshot) await saveScreenshot('visual-music-' + width + '.png');
  }
  await evaluate(`DeckLabI18n.setLocale('en')`);
  await until(() => evaluate(`visualNode('results').textContent.includes('Music playback comparison') &&
    visualNode('results').textContent.includes('Original #2') &&
    visualNode('results').textContent.includes('Both frames show the expected track title and the pause button')`),'music receipt translation');
  await evaluate(`DeckLabI18n.setLocale('zh-CN'); visualNode('results').querySelector('button').click()`);
  await until(() => evaluate(`document.getElementById('device-agent-replay-position').textContent === '1 / 2'`), 'first music image');
  await evaluate(`document.getElementById('device-agent-replay-next').click()`);
  await until(() => evaluate(`document.getElementById('device-agent-replay-event-list').textContent.includes('音乐播放对照 #2 → #4')`),
    'original music pair in the archived model request');
  assert.deepEqual(await evaluate(`visualHistoryFixture.frames.filter(row => row.case_id === 'TX-4951-1').map(row => row.frame_id)`),
    ['song-1','song-2']);
  await evaluate(`document.querySelector('#device-agent-replay button[type="submit"]').click()`);
  assert.match(await selectMusic('same'),/无结论.*0:00 → 原图 #4 · 0:00 · 两张截图相同/);
  assert.match(await selectMusic('other'),/无结论.*1:05.*曲名或播放状态不符/);
  assert.match(await selectMusic('unclear'),/无结论.*无计时读数.*无法确认曲名或播放状态/);
  assert.match(await selectMusic('fractional'),/无结论.*0:00 → 原图 #4 · 无计时读数/);
  assert.match(await selectMusic('pending'),/无结论.*无计时读数 → 原图 #4 · 无计时读数.*未收到播放状态报告/);
  assert.match(await selectMusic('incomplete'),/无结论.*对照截图记录不完整/);
  assert.equal(await evaluate(`visualNode('results').querySelectorAll('a').length`),0);
  assert.doesNotMatch(await selectMusic('legacy'),/音乐播放对照|暂停按钮/);
  assert.equal(await evaluate(`visualHistoryFixture.starts.length`),1);
  const queriedSerials = await evaluate(`[...new Set(visualHistoryFixture.history.map(item=>item.serial))]`);
  assert.deepEqual(queriedSerials,[serial]);
  return {video_frame_links:true, music_frame_links:true, music_report_states:true, volume_input_replay:true,
    archive_scoped_by_board:true, original_screenshots:true, archive_keeps_live_polling:true,
    blocked_duplicate_while_browsing:true, stale_history_pages_ignored:true, page_deduplication:true, history_read_retry:true,
    return_to_latest:true, keyboard_source_navigation:true, stale_run_progress_rejected:true,
    resume_with_catalogue_offline:true, stale_replay_rejected:true, replay_request_deduplication:true,
    replay_failure_is_scoped_and_retryable:true, interrupted_archive_receipt:true, ordered_pinyin_receipts:true};
};
