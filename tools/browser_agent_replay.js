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
    const fixture = window.agentReplayFixture = {original, frames:[], pending:[], started:[], slowSecond:true};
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
      if (init?.method === 'POST') fixture.started.push(url.pathname);
      if (url.pathname === '/api/device-agent') return Promise.resolve(Response.json({available:true,configured:true}));
      if (url.pathname === '/api/device-agent/chats') return Promise.resolve(Response.json(query.chat_id ? {
        chat, previous:'', turns:[{id:'fixture-turn',state:'completed',message:'Start',answer:'Replay ready',
          events:evidence,recorded_frames:frames}]
      } : {chats:[chat],next:''}));
      if (url.pathname === '/api/visual-case-replay' && !query.frame_id) return Promise.resolve(Response.json({
        run_state:'completed',steps:evidence,frames,
      }));
      if (url.pathname !== '/api/visual-case-replay' && url.pathname !== '/api/device-agent/frame') return original(resource,init);
      fixture.frames.push({route:url.pathname,query,signal:init.signal});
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

    return {originalPixels:true, exactMarkerCoordinates:true, retainedPreviousFrame:true, pendingFramesPrefetched:true,
      previousFrameCached:true,
      groupedReceipts:true, keyboardFocusPreserved:true, playbackRestartsAndStops:true, chatAndCaseScopes:true, closeCancelsReads:true};
  } finally {
    await evaluate('window.fetch = agentReplayFixture.original');
    await rpc('Page.removeScriptToEvaluateOnNewDocument',{identifier:preload.identifier});
  }
};
