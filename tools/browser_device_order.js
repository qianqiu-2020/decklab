'use strict';
// Actual Chromium mouse/drag events with simulated devices; no hardware service.
const assert=require('node:assert/strict'),fs=require('node:fs'),path=require('node:path'),os=require('node:os'),http=require('node:http');
const {launchBrowser,stopBrowser}=require('./browser_launch');
const root=path.resolve(__dirname,'..'),out=process.argv[2]||path.join(root,'dist/device-drag-browser');
fs.mkdirSync(out,{recursive:true});
const profile=fs.mkdtempSync(path.join(os.tmpdir(),'decklab-device-drag-'));
let devices=['A','B','C','D'].map(key=>({key,serial:key,label:'模拟设备 '+key,alive:true,state:'online',dev:'/dev/fixture-'+key,info:{},bytes:0}));
const warningMarkup=fs.readFileSync(path.join(root,'index.html'),'utf8').match(/<details class="serial-warning"[\s\S]*?<\/details>/)[0];
let warnings=[{port:'3-4',chip:'CH340',brltty_rule:true}];
const errors=[];
const server=http.createServer((req,res)=>{
  assert.equal(req.method,'GET','device sorting must never mutate the backend');
  if(req.url==='/api/devices'){res.setHeader('Content-Type','application/json');res.end(JSON.stringify({devices,usb_serial_warnings:warnings}));return;}
  if(req.url==='/'){
    res.setHeader('Content-Type','text/html');
    res.end(`<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/static/app.css">
      <div hidden><div id="device-overview"></div><div id="device-filters"></div><span id="conn-dot"></span><span id="conn-txt"></span></div>
      ${warningMarkup}<main id="fixture" style="margin:24px;width:320px;max-height:1140px;overflow:auto"><p>模拟设备 · 实际鼠标拖拽测试</p><div id="grid" class="grid" style="grid-template-columns:1fr"></div></main>
      <script src="/vendor/preact/preact.umd.js"></script><script src="/static/device-overview.js"></script>
      <script src="/static/device-card.js"></script><script src="/static/devices.js"></script><script>window.ui=DeckLabDevices.create({byId:id=>document.getElementById(id),fetch:fetch,formatBytes:n=>n+' B',age:()=> 'now',open:()=>{window.unexpectedSelection=true},getView:()=>null,isCurrent:()=>false,loadSessions(){},loadActivity(){},renderInfo(){}});ui.poll();setInterval(()=>ui.poll(),100);</script>`);return;
  }
  if(!['/static/app.css','/vendor/preact/preact.umd.js','/static/device-overview.js','/static/device-card.js','/static/devices.js'].includes(req.url)){res.statusCode=404;res.end();return;}
  res.setHeader('Content-Type',req.url.endsWith('.js')?'text/javascript':'text/css');res.end(fs.readFileSync(path.join(root,req.url)));
});
let chrome,ws;
(async()=>{
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const launched=await launchBrowser(profile);chrome=launched.chrome;
  const target=await(await fetch('http://127.0.0.1:'+launched.port+'/json/new?'+encodeURIComponent('http://127.0.0.1:'+server.address().port),{method:'PUT'})).json();
  ws=new WebSocket(target.webSocketDebuggerUrl);await new Promise((resolve,reject)=>{ws.onopen=resolve;ws.onerror=reject;});
  let id=0;const pending=new Map();
  ws.onmessage=event=>{const value=JSON.parse(event.data);
    if(value.id){const call=pending.get(value.id);pending.delete(value.id);value.error?call.reject(new Error(JSON.stringify(value.error))):call.resolve(value.result);}
    else if(value.method==='Runtime.exceptionThrown')errors.push(value.params.exceptionDetails.exception?.description||value.params.exceptionDetails.text);
  };
  const rpc=(method,params={})=>new Promise((resolve,reject)=>{const seq=++id;pending.set(seq,{resolve,reject});ws.send(JSON.stringify({id:seq,method,params}));});
  const evaluate=async expression=>{const r=await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true});if(r.exceptionDetails)throw new Error(JSON.stringify(r.exceptionDetails));return r.result.value;};
  const delay=ms=>new Promise(resolve=>setTimeout(resolve,ms));
  async function waitFor(expression){for(let n=0;n<80;n++){if(await evaluate(expression))return;await delay(25);}throw new Error('Timed out: '+expression);}
  const order=()=>evaluate('[...document.querySelectorAll("#grid>.dev")].map(c=>c.dataset.key)');
  const stored=()=>evaluate('localStorage.getItem("decklab.device-order.v1")');
  async function position(key) {
    return evaluate(`(() => {
      const card = [...document.querySelectorAll('#grid>.dev')].find(c => c.dataset.key === ${JSON.stringify(key)});
      const r = card.getBoundingClientRect();
      return {x:r.left+r.width/2, y:r.top+r.height/2, top:r.top, bottom:r.bottom, left:r.left, right:r.right, height:r.height};
    })()`);
  }
  async function begin(key) {
    const p = await position(key);
    // Hold the card near its top edge, clear of its history button and selectable log.
    const x = p.left + 12, y = p.top + 12;
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', x, y});
    await rpc('Input.dispatchMouseEvent', {type:'mousePressed', x, y, button:'left', buttons:1, clickCount:1});
    await waitFor('document.querySelector("#grid").classList.contains("reordering")');
    assert.equal(await evaluate(`(() => {
      const labels = document.querySelectorAll('.device-drag-preview');
      const selected = document.querySelector('#grid>.order-dragging');
      return labels.length === 1 && labels[0].textContent === selected.dataset.dragLabel &&
        labels[0].getAttribute('aria-hidden') === 'true' && getComputedStyle(labels[0]).pointerEvents === 'none';
    })()`), true, 'the floating label identifies exactly the held card and does not intercept input');
  }
  async function hover(x, y) {
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', x, y, button:'left', buttons:1});
    await delay(180);
  }
  async function release(x, y, cancel = false) {
    if (cancel) {
      await rpc('Input.dispatchKeyEvent', {type:'keyDown',key:'Escape',code:'Escape',windowsVirtualKeyCode:27});
      await rpc('Input.dispatchKeyEvent', {type:'keyUp',key:'Escape',code:'Escape',windowsVirtualKeyCode:27});
    }
    await rpc('Input.dispatchMouseEvent', {type:'mouseReleased', x, y, button:'left', buttons:0, clickCount:1});
    await delay(200);
    assert.equal(await evaluate('document.querySelectorAll(".device-drag-preview").length'), 0,
      'release and cancellation both remove the Preact preview');
  }
  await rpc('Runtime.enable');await rpc('Page.enable');await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1200,deviceScaleFactor:1,mobile:false});
  await waitFor('document.querySelectorAll("#grid>.dev").length===4');
  await waitFor('!document.querySelector("#serial-warning").hidden');
  await evaluate('document.querySelector("#serial-warning summary").click()');
  assert.ok(await evaluate('document.querySelector("#serial-warning-brltty code").getClientRects().length && document.querySelector("#serial-brltty-ports").textContent.includes("CH340")'));
  warnings=[];await waitFor('document.querySelector("#serial-warning").hidden');
  const first=await position('A'), initial=await stored();
  await begin('C');
  await evaluate('window.originalA=document.querySelector("#grid>.dev");true');
  await hover(first.x,first.top+12);
  assert.deepEqual(await order(),['C','A','B','D'],'holding and moving must preview the inserted card');
  assert.equal(await stored(),initial,'preview must not save order');
  assert.ok((await position('A')).top>first.top+100,'the original card must physically move down');
  devices.push({key:'E',serial:'E',label:'模拟设备 E',alive:true,state:'online',dev:'/dev/fixture-E',info:{},bytes:0});await delay(220);
  assert.equal(await evaluate('document.querySelectorAll("#grid>.dev").length'),4,'polling must defer new cards until drop');
  assert.equal(await evaluate('window.originalA===[...document.querySelectorAll("#grid>.dev")].find(c=>c.dataset.key==="A")'),true);
  const shot=await rpc('Page.captureScreenshot',{format:'png'});fs.writeFileSync(path.join(out,'device-drag-preview-fixture.png'),Buffer.from(shot.data,'base64'));
  let landing=await position('C');await release(landing.x,landing.y);await waitFor('document.querySelectorAll("#grid>.dev").length===5');
  assert.deepEqual(await order(),['C','A','B','D','E']);assert.notEqual(await stored(),initial);
  const saved=await stored();await begin('C');let bottom=await position('B');await hover(bottom.x,bottom.bottom-12);
  assert.deepEqual(await order(),['A','B','C','D','E']);await release(bottom.x,bottom.bottom-12,true);
  assert.deepEqual(await order(),['C','A','B','D','E'],'Escape during a long press must roll back');assert.equal(await stored(),saved);
  await rpc('Page.reload',{ignoreCache:true});await waitFor('document.querySelectorAll("#grid>.dev").length===5');assert.deepEqual(await order(),['C','A','B','D','E']);
  // Repeat real dragging on a multi-column overview, including a two-card row.
  await evaluate('document.querySelector("#fixture").style.width="1000px";document.querySelector("#grid").style.gridTemplateColumns="repeat(3,1fr)";');
  await begin('E');const d=await position('D');await hover(d.left+12,d.y);
  assert.deepEqual(await order(),['C','A','B','E','D'],'horizontal insertion must use the left/right landing side');
  landing=await position('E');await release(landing.x,landing.y);assert.deepEqual(await order(),['C','A','B','E','D']);
  // Keep the pointer stationary while multiple screens of devices pass under it.
  devices.push(...['F','G','H','I','J'].map(key=>({...devices[0],key,serial:key})));
  await waitFor('document.querySelectorAll("#grid>.dev").length===10');
  await evaluate(`const g=document.querySelector('#grid');g.style.cssText='grid-template-columns:1fr;height:280px;overflow:auto';g.scrollTop=g.scrollHeight`);
  const bounds=await evaluate('(()=>{const r=g.getBoundingClientRect();return {x:r.left+80,top:r.top+4,bottom:r.bottom-4}})()');
  await begin('J');await hover(bounds.x,bounds.top-8);
  await waitFor('g.scrollTop===0 && g.firstElementChild.dataset.key==="J"');
  await release(bounds.x,bounds.top-8);
  assert.equal((await order())[0],'J');
  await begin('J');await hover(bounds.x,bounds.bottom);
  await waitFor('g.scrollTop+g.clientHeight>=g.scrollHeight-1 && g.lastElementChild.dataset.key==="J"');
  await release(bounds.x,bounds.bottom);
  assert.equal((await order()).at(-1),'J');
  const afterBottom=await stored();
  await begin('J');await hover(bounds.x,bounds.top);
  await waitFor('g.scrollTop===0 && g.firstElementChild.dataset.key==="J"');
  await release(bounds.x,bounds.top,true);
  assert.equal(await stored(),afterBottom,'cancelling after edge scrolling must restore the saved order');
  assert.equal((await order()).at(-1),'J','cancel must restore the visible order');
  // The narrow layout scrolls its device strip sideways.
  await evaluate(`g.style.cssText="display:flex;width:360px;overflow-x:auto";const style=document.createElement("style");style.textContent=".grid{scroll-snap-type:x proximity}#grid>.dev{flex:0 0 180px;scroll-snap-align:start}";document.head.append(style);g.scrollLeft=g.scrollWidth`);
  const strip=await evaluate('(()=>{const r=g.getBoundingClientRect();return {left:r.left+3,right:r.right-3,y:r.top+r.height/2}})()');
  await begin('J');await hover(strip.left,strip.y);
  await waitFor('g.scrollLeft===0 && g.firstElementChild.dataset.key==="J"');
  await release(strip.left,strip.y);
  assert.equal((await order())[0],'J');
  await begin('J');await hover(strip.right,strip.y);
  await waitFor('g.scrollLeft+g.clientWidth>=g.scrollWidth-1 && g.lastElementChild.dataset.key==="J"');
  await release(strip.right,strip.y);assert.equal((await order()).at(-1),'J');
  assert.equal(await evaluate('window.unexpectedSelection===true'),false);assert.deepEqual(errors,[]);
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({long_press_mouse_drag:true,floating_label_tracks_card_and_cleans_up:true,live_neighbor_movement:true,drop_persisted:true,cancel_rolled_back:true,poll_preserved_dom:true,edge_scroll_first_and_last:true,edge_scroll_cancel:true,horizontal_edge_scroll:true,horizontal_grid:true,fixtures_only:true},null,2)+'\n');
  console.log('Device long-press drag passed: live insertion, neighbor movement, drop, cancellation, polling, vertical and horizontal edge scrolling.');
})().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{if(ws)ws.close();if(chrome)await stopBrowser(chrome);server.close();await fs.promises.rm(profile,{recursive:true,force:true,maxRetries:10,retryDelay:100});});
