'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentReplay({evaluate, rpc, until}) {
  const inPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const click = selector => inPage(selector => document.querySelector(selector).click(), selector);
  const shown = (selector, expected) => until(() => inPage((selector, expected) =>
    document.querySelector(selector)?.textContent.includes(expected), selector, expected), expected);
  const player = name => '#device-agent-replay-' + name;
  const close = () => click('#device-agent-replay button[type="submit"]');

  const installFixture = () => {
    const original = window.fetch;
    const fixture = window.agentReplayFixture = {original, frames:[], pending:[], started:[], slowSecond:true,
      liveQueries:[], livePhase:'waiting', requests:[]};
    const a = {id:'fixture-a',width:320,height:200,image_digest:'same-fixture-image'};
    const duplicate = {...a,id:'fixture-duplicate'};
    const b = {id:'fixture-b',width:400,height:240};
    const invalid = {id:'fixture-invalid',width:500,height:280};
    const chat = {id:'fixture-chat',board:'fixture-board',title:'Original chat',source:'web',state:'completed'};
    const evidence = [
      {step:0,tool:'call_model',phase:'tool-end',ok:true,at:1000,decision:'inspect the network panel'},
      {step:1,tool:'capture_desktop',phase:'tool-end',ok:true,at:1000,frame:a},
      {step:2,tool:'click_desktop',phase:'tool-end',ok:true,at:1100,frame_id:a.id,
        input:{x:160,y:80},id:'fixture-click',decision:'open network settings',outcome:'acknowledged',duration_ms:17},
      {step:3,tool:'capture_desktop',phase:'tool-end',ok:true,at:1150,frame:duplicate},
      {step:4,tool:'drag_desktop',phase:'tool-end',ok:true,at:1200,frame_id:a.id,
        input:{x:100,y:120,end_x:220,end_y:120},id:'fixture-drag',decision:'move the window',outcome:'acknowledged'},
      {step:5,tool:'capture_desktop',phase:'tool-end',ok:true,at:1900,frame:b,decision:'check the next screen'},
      {step:6,tool:'run_board_command',phase:'tool-end',ok:true,at:2000,channel:'ssh',exit_code:0,id:'fixture-shell'},
      {step:7,tool:'capture_desktop',phase:'tool-end',ok:true,at:2800,frame:invalid},
    ];
    const frames = Object.fromEntries([a,duplicate,b,invalid].map(frame => [frame.id,frame]));
    const cases = ['FIRST', 'SECOND'].map(id => ({id,title:id + ' visual case',session:'desktop',assertion:id,steps:id}));
    const board = {serial:'DEMO-002',key:'demo-k3'};
    const archived = {run_id:'fixture-multi-case',title:'Previous visual run',state:'completed',stage:'desktop',board,cases,
      results:cases.map(item => ({id:item.id,verdict:'PASS',turn_id:'turn-' + item.id}))};
    const live = {run_id:'fixture-live-run',title:'Active visual run',state:'running',stage:'desktop',board,cases,
      current_case:'FIRST',results:[]};
    const interrupted = {...live,run_id:'fixture-interrupted-run',title:'Interrupted visual run',state:'interrupted'};
    const interruptedSteps = [evidence[1], {...evidence[2],id:'receipt-before-interruption'},
      {step:3,tool:'call_model',phase:'tool-start',decision:'Inspect the next screen'}];
    const music = {previous:{index:3, step:1, at:1200, replay_frame:'song-a'},
      current:{index:5, step:2, at:10200, replay_frame:'song-b'}, same_image:false};
    const capture = ref => ({step:ref.step,at:ref.at,tool:'capture_desktop',phase:'tool-end',ok:true,
      replay_frame:ref.replay_frame,frame:{id:ref.replay_frame,width:320,height:200}});
    const model = {tool:'call_model',phase:'tool-end',ok:true};
    const musicTrace = [{step:0,tool:'capture_desktop',phase:'tool-end',ok:true,replay_frame:a.id,frame:a},
      {...model,step:'model-1'},capture(music.previous),{...model,step:'model-2'},capture(music.current),
      {...model,step:'model-3',music_comparison:{...music,current:{...music.current,step:99}}},
      {...model,step:'model-4',music_comparison:{...music,previous:{...music.previous,at:1100}}}];
    const history = run => ({run_id:run.run_id,title:run.title,state:run.state,created:Date.now()/1000,
      completed:run.results.length,total:run.cases.length,verdicts:{}});
    const liveChat = () => {
      if (fixture.livePhase === 'waiting') return Response.json({error:'会话不存在'},{status:404});
      const done = fixture.livePhase === 'finished';
      return Response.json({chat:{...chat,id:live.run_id,source:'visual',target:'Pico-ITX',title:live.title,
        board:(fixture.chatBoard || board.serial) + ':visual-runner'},
        previous:'',visual_run_state:done ? 'completed' : 'running',turns:[{
          id:'live-turn',state:done ? 'completed' : 'running',message:'正在检查桌面的用例',
          answer:done ? '原运行已完成' : '',events:[...musicTrace,
            {step:'model-5',tool:'call_model',music_comparison:music,phase:done ? 'tool-end' : 'tool-start',
            ok:done,id:done ? 'live-original-receipt' : undefined}],
        }]});
    };
    const png = (width,height,fill) => new Promise(resolve => {
      const canvas = document.createElement('canvas');
      Object.assign(canvas,{width,height});
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = fill;
      ctx.fillRect(0,0,width,height);
      canvas.toBlob(blob => resolve(new Response(blob,{headers:{'Content-Type':'image/png'}})),'image/png');
    });
    window.fetch = (resource, init) => {
      const url = new URL(resource,location.href), query = Object.fromEntries(url.searchParams);
      fixture.requests.push({route:url.pathname, method:init?.method || 'GET', query});
      // Only Device Assistant calls start work; other pages also read with POST,
      // such as the wiring entry listing control slots.
      if (init?.method === 'POST' && url.pathname.startsWith('/api/device-agent')) fixture.started.push(url.pathname);
      if (url.pathname === '/api/device-agent') return Promise.resolve(Response.json({available:true,configured:true}));
      if (url.pathname === '/api/visual-case-catalog') return Promise.resolve(Response.json({revision:'fixture',cases}));
      if (url.pathname === '/api/visual-case-run' && query.serial === board.serial) {
        return Promise.resolve(Response.json({runs:[history(live),history(archived),history(interrupted)],next:''}));
      }
      if (url.pathname === '/api/visual-case-run' && query.run_id === archived.run_id) return Promise.resolve(Response.json(archived));
      if (url.pathname === '/api/visual-case-run' && query.run_id === interrupted.run_id) return Promise.resolve(Response.json(interrupted));
      if (url.pathname === '/api/visual-case-run' && query.run_id === live.run_id) {
        fixture.liveQueries.push(query);
        return Promise.resolve(Response.json(fixture.statusWithoutBoard ? {...live,board:undefined} : live));
      }
      if (url.pathname === '/api/device-agent/chats' && query.chat_id === live.run_id) {
        if (fixture.holdLive) return new Promise(resolve => {
          fixture.pendingLive = {signal:init.signal,finish:()=>resolve(liveChat())};
        });
        return Promise.resolve(liveChat());
      }
      if (url.pathname === '/api/device-agent/chats' && query.chat_id === interrupted.run_id) {
        return Promise.resolve(Response.json({chat:{...chat,id:interrupted.run_id,source:'visual',target:'Pico-ITX',
          board:board.serial + ':visual-runner'},previous:'',visual_run_state:'interrupted',
          turns:[{id:'interrupted-turn',state:'running',message:'Interrupted before returning a result',events:interruptedSteps}]}));
      }
      if (url.pathname === '/api/device-agent/chats') return Promise.resolve(Response.json(query.chat_id ? {
        chat, previous:'', turns:[{id:'fixture-turn',state:'completed',message:'Start',answer:'Replay ready',
          events:[...evidence,{step:8,tool:'manage_terminal_input',phase:'tool-end',ok:true,channel:'ssh',
            sid:'ssh123',terminal_access:'write',confirmation:'observed'}],recorded_frames:frames}]
      } : {chats:[chat],next:''}));
      if (url.pathname === '/api/visual-case-replay' && !query.frame_id) {
        if (query.run_id === interrupted.run_id && query.case_id === 'FIRST') {
          return Promise.resolve(Response.json({run_state:'interrupted',result:{},frames:{[a.id]:a},steps:interruptedSteps}));
        }
        if (query.run_id === archived.run_id) {
          const response = () => Response.json({run_state:'completed',frames:{[a.id]:a},steps:[evidence[1],
            {...evidence[2],id:'receipt-' + query.case_id,decision:query.case_id + ' case click'}]});
          if (query.case_id === 'FIRST') return new Promise(resolve => {
            fixture.pendingCase = {signal:init.signal,finish:()=>resolve(response())};
          });
          return Promise.resolve(response());
        }
        return Promise.resolve(Response.json({run_state:'completed',steps:evidence,frames}));
      }
      if (url.pathname !== '/api/visual-case-replay' && url.pathname !== '/api/device-agent/frame') return original(resource,init);
      fixture.frames.push({route:url.pathname,query,signal:init.signal});
      if (query.frame_id === 'song-a' || query.frame_id === 'song-b')
        return png(320,200,query.frame_id === 'song-a' ? '#103050' : '#204060');
      if (query.frame_id === a.id || query.frame_id === duplicate.id) return png(a.width,a.height,'#28486c');
      if (query.frame_id === b.id) {
        if (!fixture.slowSecond) return png(b.width,b.height,'#306045');
        return new Promise(resolve => fixture.pending.push(() => png(b.width,b.height,'#306045').then(resolve)));
      }
      return png(invalid.width - 1,invalid.height,'#733b49');
    };
  };
  const preload = await rpc('Page.addScriptToEvaluateOnNewDocument',{source:'(' + installFixture + ')()'});
  await rpc('Page.reload');
  await until(() => evaluate('!!window.agentReplayFixture && !document.querySelector("#b-device-agent")?.hidden'
    + ' && !!window.DeckLabDeviceAgent'),'authorized replay fixture ready');

  try {
    await evaluate("DeckLabDeviceAgent.openCaseReplay('fixture-run','NETWORK',()=>true)");
    await shown(player('position'),'1 / 3');
    assert.deepEqual(await inPage(() => {
      const canvas = document.querySelector('#device-agent-replay-image');
      agentReplayFixture.canvas = canvas;
      const point = canvas.getContext('2d').getImageData(160,80,1,1);
      return [canvas.width,canvas.height,[...point.data],document.querySelectorAll('#device-agent-replay-event-list li').length];
    }),[320,200,[255,176,0,255],5]);
    await shown(player('decision'),'open network settings');
    await shown(player('facts'),'fixture-click');
    await shown(player('facts'),'(160, 80)');
    await shown(player('event-list'),'inspect the network panel');
    assert.deepEqual(await inPage(() => agentReplayFixture.frames.map(entry=>[entry.route,entry.query.run_id,
      entry.query.case_id,entry.query.frame_id,entry.query.format])),
      ['fixture-a','fixture-b','fixture-invalid'].map(id=>['/api/visual-case-replay','fixture-run','NETWORK',id,'png']));

    await click(player('events') + ' summary');
    await inPage(() => {
      const mark = [...document.querySelectorAll('#device-agent-replay-event-list li')]
        .find(row => row.textContent.includes('fixture-drag')).querySelector('button');
      mark.focus();
      mark.click();
      agentReplayFixture.mark = mark;
    });
    await shown(player('facts'),'(100, 120) → (220, 120)');
    assert.deepEqual(await inPage(() => {
      const context = agentReplayFixture.canvas.getContext('2d');
      return [document.activeElement === agentReplayFixture.mark,document.querySelector('#device-agent-replay-events').open,
        [...context.getImageData(100,120,1,1).data],[...context.getImageData(160,80,1,1).data]];
    }),[true,true,[255,176,0,255],[40,72,108,255]]);

    await inPage(() => {
      const slider = agentReplayFixture.slider = document.querySelector('#device-agent-replay-seek');
      slider.focus();
    });
    const arrow = {key:'ArrowRight',code:'ArrowRight',windowsVirtualKeyCode:39};
    await rpc('Input.dispatchKeyEvent',{type:'keyDown',...arrow});
    await rpc('Input.dispatchKeyEvent',{type:'keyUp',...arrow});
    await shown(player('placeholder'),'正在读取下一帧');
    assert.deepEqual(await inPage(() => [agentReplayFixture.canvas.hidden,agentReplayFixture.canvas.width,
      document.querySelector('#device-agent-replay-position').textContent,document.activeElement === agentReplayFixture.slider]),
      [false,320,'1 / 3',true]);
    await evaluate('agentReplayFixture.slowSecond = false; agentReplayFixture.pending.shift()()');
    await shown(player('position'),'2 / 3');
    await shown(player('decision'),'check the next screen');
    await shown(player('event-list'),'fixture-shell');
    assert.deepEqual(await inPage(() => {
      const canvas = document.querySelector('#device-agent-replay-image');
      return [canvas === agentReplayFixture.canvas,canvas.width,canvas.height,
        [...canvas.getContext('2d').getImageData(10,10,1,1).data],document.activeElement === agentReplayFixture.slider];
    }),[true,400,240,[48,96,69,255],true]);

    await click(player('previous'));
    await shown(player('position'),'1 / 3');
    assert.equal(await inPage(() => agentReplayFixture.frames.filter(entry => entry.query.frame_id === 'fixture-a').length),
      1, 'stepping back uses the original frame already decoded');
    await click(player('next'));
    await shown(player('position'),'2 / 3');
    await click(player('next'));
    await shown(player('placeholder'),'无法读取此帧截图 · 显示上一帧');
    await shown(player('position'),'3 / 3');
    assert.equal(await evaluate("document.querySelector('#device-agent-replay-image').width"),400,'wrong dimensions leave previous screenshot intact');
    await click(player('play'));
    await shown(player('position'),'1 / 3');
    await shown(player('play'),'暂停');
    await shown(player('position'),'3 / 3');
    await shown(player('play'),'播放');
    await close();

    await inPage(() => {agentReplayFixture.slowSecond = true; DeckLabDeviceAgent.openArchive('fixture-chat');});
    await shown('#device-agent-log','Replay ready');
    await shown('#device-agent-log','已回读原会话确认');
    await inPage(() => {
      const trace = document.querySelector('#device-agent-log .device-agent-trace');
      trace.open = true;
      const button = [...trace.querySelectorAll('button')].find(button => button.textContent === '查看回放');
      button.focus();
      agentReplayFixture.opener = button;
      button.click();
    });
    await shown(player('position'),'1 / 3');
    await until(() => evaluate('agentReplayFixture.pending.length === 1'),'chat preloads original next frame');
    const query = await inPage(() => agentReplayFixture.frames.find(entry=>entry.route === '/api/device-agent/frame').query);
    assert.deepEqual(query,{chat_id:'fixture-chat',turn_id:'fixture-turn',frame_id:'fixture-a'});
    await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.equal(await inPage(() => {
      const dialog = document.querySelector('#device-agent-replay');
      const canvas = document.querySelector('#device-agent-replay-image');
      return dialog.getBoundingClientRect().right <= innerWidth && canvas.width === 320 && canvas.height === 200;
    }),true);
    await close();
    await until(() => inPage(() => agentReplayFixture.frames.filter(entry=>entry.route === '/api/device-agent/frame'
      && entry.query.frame_id === 'fixture-b').at(-1).signal.aborted), 'closing aborts prefetched screenshots');
    assert.equal(await inPage(() => document.activeElement === agentReplayFixture.opener),true);
    await evaluate('agentReplayFixture.pending.shift()()');
    assert.deepEqual(await inPage(() => [document.querySelector('#device-agent-replay').open,
      document.querySelector('#device-agent-replay-image').width,agentReplayFixture.started]),[false,0,[]]);

    await click('#device-agent-new');
    await shown('#device-agent-log','开始一段新会话');
    assert.equal(await inPage(async () => {
      const previousReads = agentReplayFixture.frames.length;
      agentReplayFixture.opener.click();
      await new Promise(requestAnimationFrame);
      return !document.querySelector('#device-agent-replay').open &&
        agentReplayFixture.frames.length === previousReads;
    }),true,'an action rendered for the previous chat cannot open replay in the new chat');

    await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await click('#device-agent-close');
    await click('#grid [data-key="demo-k3"]');
    await click('#b-board-tests');
    await until(() => evaluate('!!document.querySelector("#board-tests-visual-tab")'), 'lazy visual case library opens');
    await click('#board-tests-visual-tab');
    await click('#board-tests-visual-history');
    await shown('#board-tests-visual-history-list','Previous visual run');
    await click('#board-tests-visual-history-list li:nth-child(2) button');
    await shown('#board-tests-visual-results','SECOND visual case');
    await inPage(() => document.querySelectorAll('#board-tests-visual-results details').forEach(row => {row.open = true;}));
    await click('#board-tests-visual-results li:nth-child(1) button');
    await until(() => evaluate('!!agentReplayFixture.pendingCase'),'first replay response remains in flight');
    await click('#board-tests-visual-results li:nth-child(2) button');
    await shown(player('facts'),'receipt-SECOND');
    await evaluate('agentReplayFixture.pendingCase.finish()');
    await inPage(async () => {await new Promise(requestAnimationFrame); await new Promise(requestAnimationFrame);});
    assert.equal(await evaluate("document.querySelector('#device-agent-replay-decision').textContent"),'SECOND case click');
    assert.deepEqual(await inPage(() => agentReplayFixture.frames.filter(entry => entry.query.run_id === 'fixture-multi-case')
      .map(entry => entry.query.case_id)),['SECOND']);
    assert.equal(await evaluate('agentReplayFixture.pendingCase.signal.aborted'),true);
    await close();

    await click('#board-tests-visual-history-list li:nth-child(1) button');
    await shown('#board-tests-visual-archive','查看实时步骤');
    await click('#board-tests-visual-archive');
    await shown('#device-agent-log','正在等待本次运行的第一条执行步骤');
    assert.equal(await evaluate("document.querySelector('#device-agent-form').hidden"),true);
    assert.ok(await evaluate('agentReplayFixture.liveQueries.length >= 2'));
    await evaluate("agentReplayFixture.livePhase = 'running'");
    await shown('#device-agent-log','正在执行');
    await evaluate('agentReplayFixture.holdLive = true');
    await until(() => evaluate('!!agentReplayFixture.pendingLive'),'hold a live review read');
    await shown('#device-agent-log','音乐播放对照 #3 → #5');
    assert.equal(await inPage(() => {
      const buttons = [...document.querySelectorAll('#device-agent-log button')].filter(button => button.textContent === '查看对照画面');
      buttons[0]?.click();
      return buttons.length;
    }),1,'pairs with a mismatched source step or timestamp have no shortcut');
    const visiblePixel = () => inPage(() => [...document.getElementById('device-agent-replay-image')
      .getContext('2d').getImageData(0,0,1,1).data]);
    await shown(player('position'),'2 / 3');
    assert.deepEqual(await visiblePixel(),[16,48,80,255]);
    await click(player('next'));
    await shown(player('position'),'3 / 3');
    assert.deepEqual(await visiblePixel(),[32,64,96,255]);
    await shown(player('event-list'),'音乐播放对照 #3 → #5');
    assert.deepEqual(await inPage(() => agentReplayFixture.frames.filter(entry => entry.query.chat_id === 'fixture-live-run' &&
      entry.query.frame_id.startsWith('song-'))
      .map(entry => [entry.query.turn_id, entry.query.frame_id])),[['live-turn','song-a'],['live-turn','song-b']]);
    await close();
    await click('#device-agent-close');
    assert.equal(await evaluate('agentReplayFixture.pendingLive.signal.aborted'),true);
    await evaluate("agentReplayFixture.holdLive = false; agentReplayFixture.livePhase = 'finished'; agentReplayFixture.pendingLive.finish()");
    assert.equal(await evaluate("document.querySelector('#device-agent').hidden"),true);
    await click('#b-device-agent');
    await shown('#device-agent-log','原运行已完成');
    await shown('#device-agent-log','live-original-receipt');

    await inPage(() => {
      agentReplayFixture.chatBoard = 'OTHER-SERIAL';
      DeckLabDeviceAgent.openArchive('fixture-live-run',{serial:'DEMO-002',target:'Pico-ITX'});
    });
    await shown('#device-agent-log','会话与图形运行不匹配');
    assert.equal(await evaluate("document.querySelector('#device-agent-log').textContent.includes('live-original-receipt')"),false);
    await inPage(() => {
      agentReplayFixture.livePhase = 'waiting';
      agentReplayFixture.statusWithoutBoard = true;
      DeckLabDeviceAgent.openArchive('fixture-live-run',{serial:'DEMO-002',target:'Pico-ITX'});
    });
    await shown('#device-agent-log','执行记录与图形运行不匹配');

    await click('#device-agent-close');
    await click('#b-board-tests');
    await until(() => evaluate('!!document.querySelector("#board-tests-visual-tab")'), 'visual case library reopens');
    await click('#board-tests-visual-tab');
    await click('#board-tests-visual-history');
    await shown('#board-tests-visual-history-list','Interrupted visual run');
    await click('#board-tests-visual-history-list li:nth-child(3) button');
    await shown('#board-tests-visual-status','已中断');
    assert.deepEqual(await inPage(() => [...document.querySelectorAll('#board-tests-visual-results li')]
      .map(row => [row.querySelector('summary').textContent, !!row.querySelector('button')])),
      [['FIRST visual case · 执行中断',true],['SECOND visual case · 未执行',false]]);
    await inPage(() => {document.querySelector('#board-tests-visual-results details').open = true;});
    await click('#board-tests-visual-results li:nth-child(1) button');
    await shown(player('facts'),'receipt-before-interruption');
    assert.deepEqual(await inPage(() => {
      const canvas = document.querySelector('#device-agent-replay-image');
      return [canvas.width,canvas.height,[...canvas.getContext('2d').getImageData(160,80,1,1).data]];
    }),[320,200,[255,176,0,255]]);
    assert.deepEqual(await inPage(() => agentReplayFixture.frames.filter(entry => entry.query.run_id === 'fixture-interrupted-run')
      .map(entry => [entry.query.case_id,entry.query.frame_id,entry.query.format])),[['FIRST','fixture-a','png']]);
    await close();
    await click('#board-tests-visual-archive');
    await shown('#device-agent-log','结果待核对');
    assert.equal(await evaluate("document.querySelector('#device-agent-log').textContent.includes('正在处理…')"),false);
    const interruptedReads = () => inPage(() => agentReplayFixture.requests.filter(item =>
      item.query.run_id === 'fixture-interrupted-run' || item.query.chat_id === 'fixture-interrupted-run').length);
    const reads = await interruptedReads();
    await new Promise(resolve => setTimeout(resolve,1700));
    assert.equal(await interruptedReads(),reads,'completed polling stops as soon as the suite reports interruption');
    assert.deepEqual(await inPage(() => agentReplayFixture.requests.filter(item => item.method === 'POST' &&
      ['/api/device-agent','/api/visual-case-run'].includes(item.route))),[]);

    return {originalPixels:true, exactMarkerCoordinates:true, retainedPreviousFrame:true, pendingFramesPrefetched:true,
      previousFrameCached:true,
      groupedReceipts:true, keyboardFocusPreserved:true, playbackRestartsAndStops:true, chatAndCaseScopes:true, closeCancelsReads:true,
      staleChatReplayIgnored:true, liveMusicFramePair:true,
      latestCaseClickWins:true, liveCaseBeforeFirstResult:true, liveReviewReopensOriginalRun:true, liveScopeMismatchRejected:true,
      interruptedCaseEvidence:true, interruptedRunStopsPolling:true};
  } finally {
    await evaluate('window.fetch = agentReplayFixture.original');
    await rpc('Page.removeScriptToEvaluateOnNewDocument',{identifier:preload.identifier});
  }
};
