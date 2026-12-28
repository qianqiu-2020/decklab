'use strict';
const {hasAsset, readAsset} = require('./browser_assets');
// Real Chromium + unmodified noVNC/xterm modules; all sessions and frames below
// are synthetic. This fixture never starts a collector or connects to a board.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {launchBrowser, stopBrowser} = require('../tools/browser_launch');
const root = path.resolve(__dirname, '..');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-desktop-browser-'));
const errors = [], requests = [];
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
const bootstrap = `
window.fixture = {sent: [], posts: [], streams: [], sockets: [], previews: [], previewHolds: [],
  board:{key:'fixture', serial:'FIXTURE-SN', connection_id:'fixture-board-link'}, sessionId:'fixture-session',
  configured:true, connection:{}, discovered:[
 {id:'rdp-found',provider:'rdp',host:'10.0.0.88',port:3389,certificate_sha256:'a'.repeat(64)},
 {id:'vnc-found',provider:'vnc',host:'10.0.0.88',port:5901}]};
DeckLabI18n.setLocale('zh-CN');
const $ = id => document.getElementById(id), noop = () => {};
document.body.classList.add('detail-open'); $('workspace').classList.add('selected');
$('detail').hidden = false;
if ($('terminal-board-identity')) {
  $('terminal-board-identity').textContent = 'Desktop fixture';
} else {
  $('d-name').textContent = 'Desktop fixture'; $('d-dev').textContent = 'Synthetic session · no hardware';
  $('d-key').textContent = 'FIXTURE';
}
$('grid').innerHTML = '<article class="dev sel"><strong>Desktop fixture</strong><p>VNC / RDP viewer fixture</p></article>';
$('d-tabs').innerHTML = '<button class="on" type="button">SSH</button><button type="button">串口</button>';
window.DeckLabShareSelection = () => fixture.board;
const nativeDecode = HTMLImageElement.prototype.decode;
HTMLImageElement.prototype.decode = function () {
  const decoded = nativeDecode.call(this);
  if (this.isConnected || !fixture.previewDecode || this.src !== 'data:image/png;base64,' + fixture.previewDecode) return decoded;
  fixture.previewDecode = null;
  // Decode with Chromium, then hold the result across paint frames before the viewer can promote it.
  return decoded.then(() => new Promise(resolve => {fixture.finishPreviewDecode = resolve;}));
};
window.fetch = async (url, options) => {
  const body = options && options.body ? JSON.parse(options.body) : null;
  if (body) fixture.posts.push({url, body});
  const desktopOpen = url === '/api/desktop/open' || url === '/api/desktop/quick-open';
  if (desktopOpen && fixture.loseOpenReply) {
    fixture.loseOpenReply = false;
    fixture.previousSession = {id:fixture.sessionId, serial:body.serial, actor:'web',
      client_id:body.client_id, connection_id:body.connection_id,auto_detect:body.auto_detect,
      auto_usb:body.auto_usb,identified_via:fixture.via};
    throw new Error('fixture lost desktop open acknowledgment');
  }
  if (fixture.workerLostOn === url) {
    fixture.configured=false;
    fixture.componentCode='desktop-component-missing';
    return {ok:false,status:409,json:async()=>({code:fixture.componentCode,error:'fixture worker changed'})};
  }
  if (desktopOpen && fixture.openError)
    return {ok:false, status:fixture.openStatus || (fixture.openError==='desktop-network-failed'?502:409),
      json:async()=>({code:fixture.openError === 'revision-conflict' ? undefined : fixture.openError, error:fixture.errorMessage || 'fixture open error',
        login_stage:fixture.loginStage,serial_hosts:fixture.serialHosts,saved_entry:fixture.savedEntry})};
  if (url === '/api/components/desktop') {
    fixture.componentReads=(fixture.componentReads || 0)+1;
    if (fixture.holdComponent) await new Promise(resolve => {fixture.resumeComponent=resolve;});
    if (fixture.componentStatus) return {ok:true,json:async()=>fixture.componentStatus};
    return {ok:true,json:async()=>({needed:true,version:'1.2.3',local_install:!!fixture.localInstall,
      package:{name:'desktop-1.2.3.zip',url:'https://example.test/desktop-1.2.3.zip',sha256:'5'.repeat(64)}})};
  }
  if (url === '/api/components/desktop?status=1')
    return {ok:true,json:async()=>({needed:!!fixture.componentInstallPending})};
  if (url === '/api/access' && fixture.componentInstallPending) {
    fixture.componentReceiptReads = (fixture.componentReceiptReads || 0) + 1;
    return {ok:true,json:async()=>({update_install_failure:{version:'1.2.3',component:'titanx',error:'unrelated failure'}})};
  }
  if (url === '/api/components/desktop/install') return {ok:true,json:async()=>({state:'installed'})};
  const setup = () => ({revision:fixture.revision || 'fixture-revision',connection:fixture.connection,quick_connect:fixture.quick,usb_recovery:fixture.usbRecovery,auto_detect:fixture.automatic,hosts:['10.0.0.88'],os_family:fixture.osFamily,suggested_user:fixture.osFamily?'':'user'});
  let data = url.startsWith('/api/desktop/sessions') ? {supported: fixture.configured, code:fixture.componentCode,
    sessions:fixture.previousSession ? [fixture.previousSession] : [], setup:setup()} :
    desktopOpen ? {session: {id:fixture.sessionId, serial:fixture.board.serial,auto_detect:body.auto_detect,
      auto_usb:body.auto_usb,identified_via:fixture.via,login_stage:fixture.stage}} : {ok: true};
  if (url.startsWith('/api/desktop/sessions?') && fixture.holdSettings) {
    await new Promise(finish => (fixture.settingsReads ||= []).push({url, finish, signal:options.signal}));
  }
  if(url==='/api/desktop/discover') {
    data={candidates:fixture.discovered,reason:fixture.discovered.length?'':'未发现 VNC／RDP 服务，可填写地址手工连接'};
    if (fixture.holdDiscovery) await new Promise(finish => (fixture.discoveryReads ||= []).push(finish));
  }
  if (url === '/api/desktop/close' && fixture.holdClose)
    await new Promise(finish => (fixture.closes ||= []).push(finish));
  if(url.startsWith('/api/desktop/preview?')) {
    fixture.previews.push(Object.fromEntries(new URL(url, location.href).searchParams));
    const failure = fixture.previewError;
    data=fixture.previewLive?{state:'watching',png_base64:fixture.previewPng || picture(640,400,'#1d4971','Agent desktop') }:
      {state:fixture.previewBusy?'busy':'waiting'};
    if (fixture.holdNextPreview) {
      fixture.holdNextPreview = false;
      await new Promise(finish => fixture.previewHolds.push({finish, signal:options?.signal}));
    }
    if (failure) return {ok:false, status:403, json:async()=>({error:failure})};
  }
  if (url === '/api/device-agent') data={available:!!fixture.agentConfigured, configured:!!fixture.agentConfigured,
    url:'https://model.example.test', runtime:fixture.agentConfigured?'ready':'unconfigured', board_commands:true};
  if (url === '/api/device-agent/config') {
    fixture.agentConfigured = true;
    data={available:true, configured:true, url:body.url+'/chat/completions', runtime:'ready', board_commands:true};
  }
  if (url.startsWith('/api/device-agent/chats?chat_id=fixture-replay')) {
    const frame = (id, image_digest) => ({tool:'capture_desktop',replay_frame:id,
      frame:{id,width:640,height:400,image_digest},decision:'frame '+id});
    const events = [{tool:'call_model'}, frame('before','blue'), {tool:'call_model'}, frame('before-copy','blue'),
      {tool:'click_desktop',input:{x:45,y:25},frame_id:'before-copy',outcome:'acknowledged',decision:'click before'},
      {tool:'call_model'}, frame('after','orange'), {tool:'call_model'}].map((event, step) =>
        ({...event,step,phase:'tool-end',ok:true}));
    data={chat:{id:'fixture-replay',source:'visual',target:'Fixture',title:'Visual replay'},
      turns:[{id:'fixture-turn',message:'Visual replay',state:'completed',answer:'Done',events}]};
  }
  if (url.startsWith('/api/device-agent/chats?chat_id=fixture-growing')) {
    const reads = fixture.growingArchiveReads = (fixture.growingArchiveReads || 0) + 1;
    const turn = (id, message) => ({id,message,state:'completed',answer:'PASS',events:[]});
    const turns = [turn('first','First case')];
    if (reads > 1) turns.push(turn('second','Next case'));
    data = {chat:{id:'fixture-growing',source:'visual',target:'Fixture'},turns,
      visual_run_state:reads === 1 ? 'running' : 'completed'};
  }
  if (url.startsWith('/api/device-agent/chats?') && fixture.directory) fixture.directory.reads++;
  if (url.startsWith('/api/device-agent/chats?before=') && fixture.directory) {
    const chats = ['fixture-interrupted','other'].map(id => ({id,source:'visual',title:id,
      target:'Fixture',principal:'owner',state:'running',started:800,updated:800}));
    Object.assign(chats[0], fixture.directory.changed);
    data = {chats,next:''};
  }
  if (url === '/api/device-agent/chats?chat_id=other')
    return {ok:false,status:503,json:async()=>({error:'No confirmation'})};
  if (url === '/api/device-agent/chats?chat_id=fixture-interrupted') {
    const reads = fixture.interruptedReads = (fixture.interruptedReads || 0) + 1;
    if (reads === 2) return {ok:false,status:503,json:async()=>({error:'Worker unreachable'})};
    if (fixture.delayInterruption) await new Promise(resolve => {fixture.resumeInterruption=resolve;});
    data = {chat:{id:'fixture-interrupted',source:'visual',target:'Fixture',principal:'owner',updated:800},
      turns:[{id:'one',message:'Original action',answer:'Partial output',state:'running',started:800,events:[]}],
      visual_run_state:reads === 1 ? 'running' : 'interrupted'};
  }
  if (url.startsWith('/api/device-agent/chats?chat_id=fixture-stream')) {
    const finished = !!fixture.finishStream;
    const answer = finished ? '## Result\\n\\n- **Passed**\\n\\n<em>raw</em> ![unsafe](https://example.test/track.png)' :
      'A **partial** reply';
    const events = [{step:1, tool:'call_model', phase:finished?'tool-end':'tool-start', ok:finished}];
    data = {chat:{id:'fixture-stream',source:'web'},turns:[
      {id:'stream-turn',message:'<b>prompt</b>',state:finished?'completed':'running',answer,events}]};
  }
  if (url.startsWith('/api/device-agent/frame?')) {
    const id=new URL(url,location.href).searchParams.get('frame_id');
    (fixture.replayFetches ||= []).push(id);
    if (id==='after') await new Promise(resolve => {fixture.releaseReplayFrame=resolve;});
    const color=id==='before'?'#123456':'#ad490f';
    const bytes=Uint8Array.from(atob(picture(640,400,color,'')), char => char.charCodeAt(0));
    return new Response(new Blob([bytes],{type:'image/png'}));
  }
  if(url==='/api/desktop/configure') {
    fixture.configured=true;fixture.connection={provider:body.provider,transport:body.transport,
      host:body.host,port:body.port,username:body.username,password_saved:true,
      certificate_sha256:body.certificate_sha256,certificate_policy:body.certificate_policy};
    data={ok:true,setup:setup()};
  }
  return {ok: true, status: 200, json: async () => data};
};
window.EventSource = class {
  constructor(url) { this.url = url; fixture.streams.push(this); }
  close() { this.closed = true; }
  emit(text, extra = {}) { if (!this.closed) this.onmessage({data: JSON.stringify(Object.assign({key: 'fixture', sid: controller.current.sid,
    off: (controller.current.off || 0) + text.length + 1, data_b64: btoa(text), alive: true}, extra))}); }
};
const controller = window.DeckLabTerminalView.create({byId: $, fetch: window.fetch,
  board: () => fixture.board, session: sid => ({kind: sid === 'serial' ? 'serial' : 'ssh', actor: 'web'}),
  onSelect: noop, takenOver: () => false, ownsInput: () => true, setInputMode: noop, updatePortLabel: noop,
  displayControls: noop,
  clearCommandDecorations: noop, clearCommandNav: noop, clearTerminalSearch: noop, renderCommandNav: noop,
  scheduleCommandNav: noop, copyText: noop, copySel: noop, findArchiveMatch: noop, loadCommands: noop});
window.fixture.controller = controller;
fixture.select = sid => { const ctx = controller.create(fixture.board.key, sid); controller.resize(); controller.start(ctx); return ctx; };
fixture.select('ssh-fixture');
function picture(width, height, color, text) {
  const source = document.createElement('canvas'); source.width = width; source.height = height;
  const paint = source.getContext('2d'); paint.fillStyle = color; paint.fillRect(0, 0, width, height);
  if (text) { paint.fillStyle = '#fff'; paint.font = '24px sans-serif'; paint.fillText(text, 32, 58);
    paint.font = '16px sans-serif'; paint.fillText('Continuous native-frame viewer · synthetic fixture', 32, 96); }
  return source.toDataURL('image/png').split(',')[1];
}
class Stream {
  constructor(url, protocol) {
    this.url = url; this.protocol = protocol; this.readyState = 0; this.sequence = 0; this.inputs = [];
    this.serial = fixture.board.serial; this.sid = new URL(url, location.href).searchParams.get('sid'); fixture.sockets.push(this);
    setTimeout(() => { this.readyState = 1; this.onopen(); this.server({type: 'ready', view_only:fixture.viewOnly === true,
      session: {id:this.sid, serial:this.serial, provider:fixture.detectedProvider || fixture.connection.provider,
        transport:fixture.transport || fixture.connection.transport || 'network'}, capabilities: {text:true,clipboard:{read:true,write:true,encoding:'utf-8'}}});
      this.frame(true); this.timer = setInterval(() => this.frame(false), 80); }, 10);
  }
  server(message) { if (this.readyState === 1) this.onmessage({data: JSON.stringify(message)}); }
  frame(reset) {
    if (reset) this.mode = (this.mode || 0) + 1;
    this.server({type: 'frame', sequence: ++this.sequence, generation: 1, frame_id: 'fixture-mode-' + this.mode,
      width: 640, height: 400, x: reset ? 0 : 32, y: reset ? 0 : 140,
      rect_width: reset ? 640 : 64, rect_height: reset ? 400 : 40,
      mime: 'image/png', png_base64: reset ? picture(640, 400, '#1d4971', 'DeckLab desktop') :
        picture(64, 40, this.sequence % 2 ? '#47c08c' : '#e5b864'), reset});
  }
  send(value) {
    const message = JSON.parse(value); fixture.sent.push(message);
    if (message.event) this.inputs.push(message.event);
    if (message.type === 'input' && message.frame_id !== 'fixture-mode-' + this.mode) {
      this.server({type:'error',error:'fixture rejected stale observation',needs_observation:true}); return;
    }
    if (message.type === 'observed') setTimeout(() => this.server({type:'observed',ok:true,frame_id:message.frame_id,sequence:message.sequence}), 1);
    if (message.type === 'heartbeat') setTimeout(() => this.server({type:'heartbeat',ok:true}), 1);
    if (message.type === 'input' || message.type === 'release_all') setTimeout(() => {
      if (message.event && message.event.type === 'clipboard-read') {
        if (fixture.holdRemoteClipboard) {
          const deliver = this.onmessage;
          this.finishClipboard = text => {
            deliver({data:JSON.stringify({type:'clipboard',text,encoding:'utf-8'})});
            deliver({data:JSON.stringify({type:'ack',seq:message.seq,ok:true})});
          };
          return;
        } else this.server({type:'clipboard',text:'Remote fixture text',encoding:'utf-8'});
      }
      this.server({type: 'ack', seq: message.seq, ok: true});
      if (message.type === 'release_all') this.frame(true);
    }, 5);
  }
  close() { clearInterval(this.timer); this.readyState = 3; if (this.onclose) this.onclose(); }
}
fixture.desktop = DeckLabDesktop.create({byId: $, fetch: window.fetch, clientId: 'fixture-page',
  copyText: DeckLabUI.copyText, isOwner: () => fixture.owner !== false, canPreview: () => true,
  streamHostAllowed: () => fixture.streamHostAllowed,
  showSerial: () => { fixture.serialSelected = true; },
  showSSH: () => { fixture.sshSelected = true; },
  getView: () => controller.current, websocketFactory: (url, protocol) => new Stream(url, protocol)});
fixture.desktop.refresh(controller.current);
fixture.ready = true;
`;
const markdownRoute = '/vendor/markdown-it/markdown-it.min.js';
const scripts = ['vendor/xterm.js', 'vendor/addon-fit.js', 'vendor/preact/preact.umd.js',
  'static/i18n.js', 'static/ui-common.js', 'static/tasks.js',
  'static/terminal-view.js', 'static/desktop.js'];
const htmlSource = fs.readFileSync(process.env.DECKLAB_DESKTOP_TEST_HTML || path.join(root, 'index.html'), 'utf8');
const server = http.createServer((req, res) => {
  const route = new URL(req.url, 'http://fixture').pathname; requests.push(route);
  if (route === '/') {
    const html = htmlSource.replace(/<script\b[^>]*>[\s\S]*?<\/script>/g, '')
      .replace('</body>', scripts.map(file => '<script src="/' + file + '"></script>').join('') +
        '<script src="/fixture.js"></script><script src="/static/device-agent.js"></script></body>');
    res.setHeader('Content-Type', 'text/html'); res.end(html); return;
  }
  if (route === '/fixture.js') { res.setHeader('Content-Type', 'text/javascript'); res.end(bootstrap); return; }
  if (!route.startsWith('/static/') && !route.startsWith('/vendor/')) { res.statusCode = 404; res.end(); return; }
  const filename = path.resolve(root, '.' + route);
  if (!filename.startsWith(root + path.sep) || !hasAsset(route, root)) { res.statusCode = 404; res.end(); return; }
  res.setHeader('Content-Type', route.endsWith('.js') ? 'text/javascript' : route.endsWith('.css') ? 'text/css' :
    route.endsWith('.svg') ? 'image/svg+xml' : route.endsWith('.png') ? 'image/png' : 'text/plain');
  res.end(readAsset(route, root));
});
let chrome, ws;
(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const address = 'http://127.0.0.1:' + server.address().port;
  const launched = await launchBrowser(profile, ['--no-proxy-server', '--host-resolver-rules=MAP desktop.test 127.0.0.1']); chrome = launched.chrome;
  const tab = await (await fetch('http://127.0.0.1:' + launched.port + '/json/new?' + encodeURIComponent(address), {method: 'PUT'})).json();
  ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });
  let id = 0; const pending = new Map();
  ws.onmessage = event => {
    const message = JSON.parse(event.data);
    if (message.id) {
      const call = pending.get(message.id); pending.delete(message.id);
      if (message.error) call.reject(new Error(JSON.stringify(message.error))); else call.resolve(message.result);
    } else if (message.method === 'Runtime.exceptionThrown') errors.push(message.params.exceptionDetails.exception?.description || message.params.exceptionDetails.text);
  };
  const rpc = (method, params = {}) => new Promise((resolve, reject) => { const mid = ++id; pending.set(mid, {resolve, reject}); ws.send(JSON.stringify({id: mid, method, params})); });
  const evaluate = async expression => {
    const result = await rpc('Runtime.evaluate', {expression, returnByValue: true, awaitPromise: true, userGesture: true});
    if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails)); return result.result.value;
  };
  const until = async (expression, label) => {
    for (let n = 0; n < 100; n++) { if (await evaluate(expression)) return; await delay(50); }
    throw new Error('Timed out: ' + label + '\n' + await evaluate('document.getElementById("desktop-status")?.textContent || ""') +
      (errors.length ? '\n' + errors.join('\n') : ''));
  };
  await rpc('Runtime.enable'); await rpc('Page.enable');
  const output = process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root, 'dist', 'desktop-stream-frontend'); fs.mkdirSync(output, {recursive: true});
  await rpc('Emulation.setDeviceMetricsOverride', {width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false});
  await until('window.fixture && fixture.ready && !document.getElementById("b-desktop").hidden', 'fixture startup');
  assert.equal(requests.includes(markdownRoute), false, 'startup does not download the assistant renderer');
  if (process.argv.includes('--auto-detect-only')) {
    // A forwarded port can serve the page but be unable to carry the desktop stream.
    await evaluate(`fixture.streamHostAllowed=false; fixture.configured=false; fixture.quick=true;
      fixture.automatic=true; $('b-desktop').click(); $('b-desktop').click()`);
    await until(`$('desktop-overlay').offsetWidth && $('desktop-overlay').textContent.includes('转发端口')`,
      'invalid stream address explains how to reconnect');
    assert.equal(await evaluate('fixture.posts.length + fixture.sockets.length'), 0,
      'a known address mismatch must not start a desktop on the board');
    await evaluate(`delete fixture.streamHostAllowed; $('desktop-close').click()`);
    await evaluate(`fixture.configured=false; fixture.quick=true; fixture.automatic=true;
      fixture.openError='desktop-ssh-required'; fixture.serialHosts=['192.0.2.47'];
      fixture.errorMessage='已通过串口确认板卡。请先在 SSH 设置配置免密登录或保存本板账号';
      $('b-desktop').click(); $('b-desktop').click()`);
    await until(`$('desktop-open-ssh')?.offsetWidth && $('desktop-open-network')?.offsetWidth`, 'serial to SSH recovery');
    assert.deepEqual(await evaluate("fixture.posts.map(x => x.body)"),[{serial:'FIXTURE-SN',key:'fixture',client_id:'fixture-page',
      connection_id:'fixture-board-link',auto_detect:true,revision:'fixture-revision'}]);
    for (const width of [390, 1200]) {
      await rpc('Emulation.setDeviceMetricsOverride', {width,height:760,deviceScaleFactor:1,mobile:false});
      await until(`['desktop-open-ssh','desktop-open-network','desktop-open-serial'].every(id => {
        const box=$(id).getBoundingClientRect();
        return box.width>0 && box.left>=0 && box.right<=innerWidth && box.bottom<=innerHeight;
      })`, 'visible retry choices');
      const shot = await rpc('Page.captureScreenshot',{format:'png'});
      fs.writeFileSync(path.join(output,'desktop-recovery-serial-'+width+'.png'),Buffer.from(shot.data,'base64'));
    }
    await evaluate(`$('desktop-open-ssh').click()`);
    await until(`fixture.sshSelected && $('desktop-panel').hidden`, 'go to board SSH');
    await evaluate(`$('b-desktop').click()`);
    await until(`$('desktop-open-network')?.offsetWidth`, 'manual recovery');
    await evaluate(`$('desktop-open-network').click()`);
    await until(`$('desktop-host').value==='192.0.2.47' && $('desktop-host').offsetWidth`, 'current network host');
    assert.equal(await evaluate("$('desktop-password').value"),'');
    await evaluate(`$('desktop-protocol').value='auto'; $('desktop-protocol').dispatchEvent(new Event('change',{bubbles:true}))`);
    await until(`$('desktop-stock-help').textContent.includes('SSH') && !$('desktop-host').offsetWidth && !$('desktop-password').offsetWidth`,
      'combined desktop option');
    const shot=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,'desktop-combined.png'),Buffer.from(shot.data,'base64'));
    await evaluate(`fixture.openError=null; fixture.detectedProvider='rdp'; fixture.via='serial-ssh';
      fixture.transport='network'; $('desktop-save-connect').click()`);
    await until(`fixture.sockets.length===1`, 'auto mode saved and opened');
    const calls=await evaluate("fixture.posts.slice(-2)");
    assert.equal(calls[0].body.transport,'auto');
    assert.equal(calls[0].body.connection_id,'fixture-board-link');
    assert.ok(!('password' in calls[0].body) && !('host' in calls[0].body));
    assert.equal(calls[1].body.auto_detect,true);

    const reloadDesktop = async () => {
      await evaluate('fixture.ready=false');
      await rpc('Page.reload');
      await until('window.fixture?.ready && !fixture.posts.length', 'reloaded desktop');
    };
    const savedRDP = `fixture.quick=true; fixture.automatic=true; fixture.usbRecovery=true;
      fixture.connection={provider:'rdp',transport:'network',host:'192.0.2.21',port:3389,username:'rdp',password_saved:true};`;
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:760,deviceScaleFactor:1,mobile:false});
    await reloadDesktop();
    await evaluate(`fixture.quick=true; fixture.automatic=true; fixture.usbRecovery=true;
      fixture.connection={provider:'rdp',transport:'usb'};
      fixture.openError='desktop-usb-unavailable'; fixture.loginStage='login'; $('b-desktop').click()`);
    await until(`$('desktop-auto-detect')?.offsetWidth && $('desktop-recovery-title').textContent.includes('USB ADB')`,
      'USB reached the login screen but could not verify the desktop entry');
    await evaluate(`fixture.openError='desktop-ssh-required'; $('desktop-auto-detect').click()`);
    await until(`$('desktop-open-ssh')?.offsetWidth`, 'explicit serial fallback prompts for SSH');
    await evaluate(`$('desktop-open-ssh').click()`);
    await until(`fixture.sshSelected && $('b-desktop').textContent.includes('继续自动识别桌面')`, 'same board can resume from SSH');
    assert.equal(await evaluate('fixture.posts.length'),2);
    const resumeButton = await evaluate(`(() => { const b=$('b-desktop').getBoundingClientRect();
      return {width:b.width, left:b.left, right:b.right, viewport:innerWidth}; })()`);
    assert.ok(resumeButton.width>0 && resumeButton.left>=0 && resumeButton.right<=resumeButton.viewport,JSON.stringify(resumeButton));
    const resumeShot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,'desktop-resume-ssh-390.png'),Buffer.from(resumeShot.data,'base64'));
    await evaluate(`fixture.openError=null; fixture.via='serial-ssh'; fixture.transport='network';
      $('b-desktop').click(); $('b-desktop').click()`);
    await until(`fixture.sockets.length===1 && fixture.sent.some(m=>m.type==='observed')`, 'SSH return shows a live desktop');
    assert.deepEqual(await evaluate(`fixture.posts.map(p => [p.url,!!p.body.auto_detect])`),
      [['/api/desktop/quick-open',false],['/api/desktop/quick-open',true],['/api/desktop/quick-open',true]]);
    await evaluate(`fixture.revision='fixture-updated'; fixture.openError='revision-conflict';
      fixture.connection={provider:'rdp',transport:'auto'}; $('desktop-refresh').click()`);
    await until(`$('desktop-overlay').textContent.includes('核对当前桌面设置')`, 'stale desktop settings require a fresh click');
    assert.equal(await evaluate('fixture.posts.length'),5);
    assert.equal(await evaluate('fixture.posts.at(-1).body.revision'),'fixture-revision');
    await evaluate(`fixture.openError=null; $('desktop-refresh').click()`);
    await until('fixture.sockets.length===2', 'reconnect uses the new revision');
    assert.equal(await evaluate('fixture.posts.at(-1).body.revision'),'fixture-updated');

    await reloadDesktop();
    await evaluate(savedRDP + `fixture.stage='initial'; $('b-desktop').click()`);
    await until(`fixture.sent.some(m=>m.type==='observed')`, 'manual RDP setup reached the first frame');
    await evaluate(`fixture.sockets[0].close()`);
    await until(`$('desktop-overlay').textContent.includes('重新连接画面')`, 'network setup must not retry credentials in the background');
    assert.equal(await evaluate('fixture.posts.length'),1);
    await reloadDesktop();
    await evaluate(savedRDP + `fixture.openError='desktop-connection-timeout'; fixture.openStatus=502;
      fixture.errorMessage='fixture connection failure'; $('b-desktop').click()`);
    await until(`$('desktop-auto-detect')?.offsetWidth`, 'saved entry timeout offers auto-detection');
    assert.equal(await evaluate("$('desktop-recovery-title').innerText"), '远程桌面连接超时');
    assert.equal(await evaluate('fixture.posts.length'),1);
    await evaluate('DeckLabI18n.setLocale("en")');
    await until(`$('desktop-recovery-title').innerText.includes('timed out')`, 'timeout recovery title in English');
    await evaluate("$('desktop-auto-detect').click()");
    await until(`$('desktop-overlay').offsetWidth && $('desktop-overlay').innerText.includes('timed out') &&
      $('desktop-overlay').innerText.includes('Reconnect viewer') && $('desktop-refresh').offsetWidth`,
      'automatic detection timeout offers a manual reconnect');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await until(`$('desktop-overlay').innerText.includes('连接超时') && $('desktop-overlay').innerText.includes('重新连接画面')`,
      'timeout guidance in Chinese');
    assert.equal(await evaluate("$('desktop-error-details').textContent"),'fixture connection failure');
    assert.deepEqual(await evaluate('fixture.posts.map(p=>[p.url,!!p.body.auto_detect])'),
      [['/api/desktop/quick-open',false],['/api/desktop/quick-open',true]]);
    await reloadDesktop();
    await evaluate(savedRDP + `fixture.openError='desktop-authentication-failed'; fixture.openStatus=502;
      fixture.savedEntry=true; fixture.loginStage='usb-unavailable'; $('b-desktop').click()`);
    await until(`$('desktop-auto-detect')?.offsetWidth && $('desktop-retry-saved')?.offsetWidth`, 'saved entry refusal via quick-open');
    assert.equal(await evaluate('fixture.posts.length'),1);
    assert.equal(await evaluate('fixture.posts[0].url'),'/api/desktop/quick-open');
    assert.ok(await evaluate(`!fixture.posts[0].body.auto_detect && !$('desktop-auto-usb')`));
    await until(`['desktop-auto-detect','desktop-retry-saved','desktop-open-serial'].every(id=>{
      const box=$(id).getBoundingClientRect(); return box.width>0 && box.left>=0 && box.right<=innerWidth && box.bottom<=innerHeight;
    })`, 'saved entry recovery controls fit the phone viewport');
    const recoveryShot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,'desktop-saved-recovery-390.png'),Buffer.from(recoveryShot.data,'base64'));
    await reloadDesktop();
    await evaluate(savedRDP + `fixture.localInstall=true; fixture.openError='desktop-component-missing'; $('b-desktop').click()`);
    await until(`$('desktop-auto-detect')?.offsetWidth`, 'rejection remembered after reload');
    assert.equal(await evaluate('fixture.posts.length'),0,'refresh never retries the old credentials');
    await evaluate(`$('desktop-auto-detect').click()`);
    await until(`$('desktop-component-install').offsetWidth`, 'component install offered on a temporary automatic connection');
    await evaluate(`$('desktop-component-install').click(); $('desktop-component-install').click()`);
    await until(`$('desktop-component-reconnect').offsetWidth`, 'wait for the user to reconnect');
    assert.deepEqual(await evaluate('fixture.posts.map(p=>p.url)'),['/api/desktop/quick-open','/api/components/desktop/install']);
    await evaluate(`fixture.openError='desktop-busy'; fixture.openStatus=423;
      fixture.previousSession={id:'previous-desktop',client_id:'another-page'}; fixture.holdClose=true;
      $('desktop-component-reconnect').click(); $('desktop-component-reconnect').click()`);
    await until(`$('desktop-replace').offsetWidth`, 'previous desktop still needs confirmation');
    await evaluate(`window.confirm=()=>true; $('desktop-replace').click(); $('desktop-replace').click()`);
    await until('fixture.closes?.length===1', 'one confirmed close');
    await evaluate(`fixture.openError=null; fixture.previousSession=null; fixture.loseOpenReply=true;
      fixture.via='serial-ssh'; fixture.transport='network'; fixture.detectedProvider='rdp'; fixture.closes[0]()`);
    await until('fixture.sockets.length===1 && fixture.sent.some(m=>m.type==="observed")', 'recover the existing session after a lost reply');
    const attempts = await evaluate('fixture.posts');
    assert.deepEqual(attempts.map(p=>p.url),['/api/desktop/quick-open','/api/components/desktop/install',
      '/api/desktop/quick-open','/api/desktop/close','/api/desktop/quick-open']);
    assert.equal(attempts[0].body.auto_detect,true);
    assert.deepEqual(attempts[2].body,attempts[0].body);
    assert.deepEqual(attempts[4].body,attempts[0].body);
    assert.equal(attempts[3].body.sid,'previous-desktop');

    await reloadDesktop();
    await evaluate(`fixture.configured=false; fixture.componentCode='desktop-component-missing';
      fixture.componentStatus={platform:'darwin',needed:true,local_install:false};
      $('b-desktop').click(); $('b-desktop').click()`);
    await until(`/Apple 芯片版 DMG.*双击「安装 DeckLab」/.test($('desktop-component-status').textContent) || fixture.posts.length`,
      'Mac setup instructions shown before any connection or discovery');
    assert.deepEqual(await evaluate('fixture.posts'), [], 'a missing component cannot discover a service on the board');
    assert.equal(await evaluate('fixture.componentReads'), 1);
    assert.ok(await evaluate(`$('desktop-component-status').innerText.includes('Apple') &&
      $('desktop-component-install').hidden && $('desktop-component-download').hidden &&
      $('desktop-component-command').hidden && $('desktop-settings').hidden && $('desktop-refresh').offsetWidth`));
    const macShot = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output,'desktop-missing-mac.png'),Buffer.from(macShot.data,'base64'));
    await evaluate('DeckLabI18n.setLocale("en")');
    await until(`/Apple silicon DMG.*double-click Install DeckLab/.test($('desktop-component-status').innerText) &&
      $('desktop-refresh').innerText.includes('Reconnect')`,
      'Mac installation guidance can switch language');
    await evaluate(`DeckLabI18n.setLocale('zh-CN'); fixture.configured=true; fixture.componentCode=undefined; fixture.quick=true;
      $('desktop-refresh').click(); $('desktop-refresh').click()`);
    await until('fixture.sent.some(m=>m.type==="observed")', 'manual reconnect reads capabilities after installation');
    assert.deepEqual(await evaluate('fixture.posts.map(p=>p.url)'), ['/api/desktop/quick-open']);
    assert.ok(await evaluate(`$('desktop-component').hidden && $('desktop-screen').offsetWidth &&
      $('desktop-disconnect').offsetWidth && $('desktop-scale').offsetWidth`), 'live session controls restored');

    // The bundle can change after the first capability read. A failed open or
    // discovery must not turn a missing worker into a retry with saved credentials.
    for (const action of ['open', 'discover']) {
      await reloadDesktop();
      await evaluate(`fixture.configured=${action === 'open'}; fixture.workerLostOn='/api/desktop/${action}';
        fixture.componentStatus={platform:'darwin',needed:true,local_install:false};
        fixture.holdComponent=true; $('b-desktop').click()`);
      await until('typeof fixture.resumeComponent==="function"', 'worker removed during ' + action);
      assert.ok(await evaluate(`$('desktop-settings').hidden && $('desktop-connection').hidden &&
        !$('desktop-disconnect').offsetWidth && !$('desktop-fullscreen').offsetWidth && !$('desktop-scale').offsetWidth`),
        'no session or connection controls for a missing worker');
      await evaluate(`fixture.holdComponent=false; $('desktop-refresh').click(); $('desktop-refresh').click()`);
      await until(`fixture.componentReads===2 && $('desktop-component-status').innerText.includes('Apple')`,
        'reconnect only refreshes unavailable component and capabilities');
      assert.deepEqual(await evaluate('fixture.posts.map(p=>p.url)'), ['/api/desktop/' + action]);
      await evaluate(`fixture.componentStatus={needed:false}; fixture.resumeComponent()`);
      await delay(80);
      assert.ok(await evaluate(`$('desktop-component-status').innerText.includes('Apple') && $('desktop-component-reconnect').hidden`),
        'late status cannot mark a later missing component as ready');
    }

    await reloadDesktop();
    await evaluate(`fixture.configured=false; fixture.owner=false;
      fixture.componentCode='desktop-component-missing'; $('b-desktop').click()`);
    await until(`$('desktop-component-status').textContent.includes('联系工位管理员')`, 'missing component for a shared viewer');
    assert.ok(await evaluate('!fixture.componentReads && !fixture.posts.length'));
    assert.deepEqual(errors,[]);
    console.log('Desktop auto detection, SSH settings, narrow recovery, saved refusal, refresh, component, takeover and lost reply passed');
    return;
  }
  if (process.argv.includes('--controls-only')) {
    await evaluate(`fixture.configured=false; fixture.discovered=[];
      fixture.connection={provider:'rdp',host:'192.0.2.10',port:3389,username:'rdp',password_saved:true};
      $('b-desktop').click()`);
    await until(`!$('desktop-connection').hidden && !$('desktop-detect').disabled`, 'saved network connection editor');
    assert.equal(await evaluate("$('desktop-agent').checked"), true, 'legacy settings without a policy default to allowed');
    await evaluate(`fixture.editDesktop = (id, value, type='input') => {
      $(id).value=value; $(id).dispatchEvent(new Event(type,{bubbles:true}));
    }; fixture.editDesktop('desktop-password','fixture-password'); $('desktop-agent').click()`);
    assert.equal(await evaluate(`$('desktop-password').value`), 'fixture-password', 'changing Agent access preserves the draft password');
    for (const [id, value, event] of [['desktop-user','fixture-user','input'], ['desktop-host','192.0.2.11','input'],
      ['desktop-port','3390','input'], ['desktop-protocol','vnc','change']]) {
      await evaluate(`fixture.editDesktop('desktop-password','fixture-password'); fixture.editDesktop(${JSON.stringify(id)},${JSON.stringify(value)},${JSON.stringify(event)})`);
      assert.equal(await evaluate(`$('desktop-password').value`), '', `${id} changes where the password would be sent`);
    }
    await evaluate(`$('desktop-connection').requestSubmit()`);
    await until(`fixture.sockets.length===1 && $('desktop-overlay').hidden`, 'connect to the edited VNC address');
    const saved = await evaluate(`fixture.posts.find(post=>post.url==='/api/desktop/configure').body`);
    assert.deepEqual([saved.provider,saved.host,saved.port,saved.allow_agent], ['vnc','192.0.2.11',5900,false]);
    assert.ok(!Object.hasOwn(saved,'password') && !Object.hasOwn(saved,'reuse_password'), 'no previous credentials reach the new endpoint');
    await evaluate(`fixture.editDesktop('desktop-scale','0.5','change')`);
    await until(`$('desktop-image').getBoundingClientRect().width===320`, '50 percent scales the live desktop');
    await evaluate(`$('desktop-float').click(); $('desktop-scale').value='1.5'; $('desktop-refresh').click()`);
    await until(`fixture.sockets.length===2 && $('desktop-overlay').hidden`, 'reconnect the floating desktop');
    assert.equal(await evaluate(`$('desktop-scale').value`), '0.5', 'the selected scale survives reconnect');
    assert.equal(await evaluate(`$('desktop-image').getBoundingClientRect().width`), 320, 'reconnect uses the selected scale');
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product,
      credentialClearedAfterTargetChange:true, selectedScalePreserved:true}));
    return;
  }
  if (process.argv.includes('--connection-only')) {
    await evaluate(`fixture.holdSettings=true; fixture.configured=false;
      fixture.connection={host:'192.0.2.10'}; $('b-desktop').click(); $('b-desktop').click();`);
    await until('fixture.settingsReads?.length === 1', 'one live capability read');
    const firstQuery = new URL(await evaluate('fixture.settingsReads[0].url'), address).searchParams;
    assert.deepEqual([...firstQuery], [['key','fixture'],['serial','FIXTURE-SN'],['sid',''],['client_id','fixture-page']]);
    await evaluate(`$('desktop-close').click(); fixture.connection={host:'192.0.2.11'}; $('b-desktop').click()`);
    await until('fixture.settingsReads.length === 2', 'closed capability read is restarted');
    assert.equal(await evaluate('fixture.settingsReads[0].signal.aborted'), true);
    await evaluate('fixture.holdSettings=false; fixture.settingsReads[1].finish()');
    await until("!$('desktop-connection').hidden && $('desktop-host').value === '192.0.2.11'",
      'new settings opens for the current attachment');
    await evaluate('fixture.settingsReads[0].finish()');
    await delay(100);
    assert.equal(await evaluate("$('desktop-host').value"), '192.0.2.11');
    await evaluate(`$('desktop-setup-close').click(); fixture.connection={}; fixture.configured=true; fixture.quick=true; fixture.loseOpenReply=true;
      $('b-desktop').click(); $('b-desktop').click();`);
    await until("fixture.sent.some(message => message.type === 'observed')", 'owner resumes the original session after a lost reply');
    assert.equal(await evaluate("fixture.posts.filter(post => post.url === '/api/desktop/quick-open').length"), 1);
    assert.equal(await evaluate("$('desktop-replace').hidden"), true);
    await evaluate(`fixture.sessionCanvas=$('desktop-image'); fixture.sessionControls=$('desktop-controls');
      $('desktop-settings').click(); fixture.holdDiscovery=true;
      fixture.discovered=[{id:'previous',provider:'vnc',host:'192.0.2.12',port:5900}]; $('desktop-detect').click();`);
    await until('fixture.discoveryReads?.length === 1', 'hold discovery during a live-session settings visit');
    await evaluate(`$('desktop-setup-close').click(); $('desktop-settings').click();
      fixture.discovered=[{id:'current',provider:'rdp',host:'192.0.2.13',port:3389}]; $('desktop-detect').click();`);
    await until('fixture.discoveryReads.length === 2', 'reopened settings can start fresh discovery');
    await evaluate('fixture.discoveryReads[1]()');
    await until("$('desktop-host').value === '192.0.2.13'", 'latest discovery fills the form');
    assert.equal(await evaluate("fixture.sessionCanvas===$('desktop-image') && fixture.sessionControls===$('desktop-controls')"), true,
      'changing desktop layout keeps the canvas and session controls mounted');
    await evaluate('fixture.discoveryReads[0]()');
    await delay(100);
    assert.equal(await evaluate("$('desktop-services').value"), 'current');
    await evaluate(`const user=$('desktop-user'); user.value='fixture-user'; user.dispatchEvent(new Event('input',{bubbles:true}));
      fixture.holdClose=true; const form=$('desktop-connection');
      for(let i=0;i<2;i++) form.dispatchEvent(new Event('submit',{cancelable:true,bubbles:true}));`);
    await until('fixture.closes?.length === 1', 'one session close before applying settings');
    assert.deepEqual(await evaluate(`fixture.posts.filter(post => post.url === '/api/desktop/close').at(-1).body`),
      {key:'fixture',serial:'FIXTURE-SN',client_id:'fixture-page',sid:'fixture-session'});
    await evaluate(`fixture.controller.current.connectionId='fixture-new-link'; fixture.desktop.refresh(fixture.controller.current);
      fixture.closes[0]();`);
    await delay(100);
    assert.equal(await evaluate("fixture.posts.filter(post => post.url === '/api/desktop/configure').length"), 0,
      'stale release cannot write settings for the latest attachment');
    await evaluate(`fixture.holdClose=true; fixture.closes=[];
      fixture.previousSession={id:'fixture-previous-session'}; fixture.openError='desktop-busy';
      $('b-desktop').click();`);
    await until(`!$('desktop-replace').hidden`, 'earlier desktop session can be replaced');
    await evaluate(`window.confirm=()=>true; $('desktop-replace').click(); $('desktop-replace').click();`);
    await until('fixture.closes.length === 1', 'only one confirmed close of the previous session');
    assert.deepEqual(await evaluate(`fixture.posts.filter(post => post.url === '/api/desktop/close').at(-1).body`),
      {key:'fixture',serial:'FIXTURE-SN',client_id:'fixture-page',sid:'fixture-previous-session',
        takeover:true,connection_id:'fixture-new-link'});
    const opens = await evaluate(`fixture.posts.filter(post => post.url === '/api/desktop/quick-open').length`);
    await evaluate('fixture.openError=null; fixture.previousSession=null; fixture.closes[0]();');
    await until(`fixture.posts.filter(post => post.url === '/api/desktop/quick-open').length === ${opens + 1}`,
      'desktop reopens only after the original close is confirmed');
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, oneCapabilityRead:true,
      preservesSessionScope:true, cancelledSettingsIgnored:true, oneQuickOpen:true, recoveredOriginalSession:true, reopenedDiscovery:true,
      staleDiscoveryIgnored:true, duplicateSaveBlocked:true, staleReleaseCannotConfigure:true,
      previousSessionClosedBeforeOpen:true}));
    return;
  }
  if (process.argv.includes('--input-only')) {
    await require('./desktop-browser-input')({rpc, evaluate, until, output});
    assert.deepEqual(errors, []);
    return;
  }
  await evaluate(`fixture.usbRecovery=true; fixture.quick=false; fixture.connection={provider:'rdp',transport:'network'};
    fixture.openError='desktop-authentication-failed'; $('b-desktop').click()`);
  await until(`!$('desktop-recovery').hidden && !!$('desktop-retry-saved')`, 'saved RDP authentication recovery');
  assert.ok(await evaluate(`$('desktop-recovery').textContent.includes('Linux') && !$('desktop-settings').hidden &&
    $('desktop-screen').hidden && !$('desktop-error').hidden && !!$('desktop-auto-usb')`));
  const rejectedPosts = await evaluate('fixture.posts.length');
  const authShot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(output,'desktop-rdp-login.png'), Buffer.from(authShot.data,'base64'));
  await evaluate(`$('desktop-close').click(); $('b-desktop').click()`);
  await until(`!$('desktop-recovery').hidden && $('desktop-error').hidden`, 'remember rejection without inventing a new error');
  assert.equal(await evaluate('fixture.posts.length'), rejectedPosts);
  await evaluate(`$('desktop-retry-saved').click()`);
  await until(`!$('desktop-recovery').hidden && !$('desktop-error').hidden`, 'explicit retry of saved RDP');
  assert.equal(await evaluate('fixture.posts.length'), rejectedPosts + 1);
  await evaluate(`$('desktop-close').click(); fixture.usbRecovery=true; fixture.quick=true; fixture.connection={provider:'rdp',transport:'network'};
    fixture.openError='desktop-network-failed'; fixture.loginStage='lxqt-initial'; $('b-desktop').click()`);
  await until(`!$('desktop-recovery').hidden && !!$('desktop-auto-usb')`, 'USB recovery after network failure');
  assert.ok(await evaluate(`$('desktop-recovery').textContent.includes('通过 USB 自动连接') && $('desktop-login-guide').hidden`));
  const recoveryShot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(output,'desktop-recovery-usb.png'), Buffer.from(recoveryShot.data,'base64'));
  await evaluate(`fixture.loginStage='lxqt-not-installed'; fixture.openError='desktop-network-failed';
    $('desktop-close').click(); fixture.quick=false; fixture.connection={provider:'vnc'}; $('b-desktop').click()`);
  await until(`!$('desktop-recovery').hidden && $('desktop-recovery').textContent.includes('Minimal')`, 'minimal image guidance');
  assert.ok(await evaluate(`!$('desktop-auto-usb') && $('desktop-screen').hidden && $('desktop-input-tools').hidden`));
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:780, deviceScaleFactor:1, mobile:false});
  await until(`$('desktop-open-serial').offsetWidth>0 && $('desktop-open-serial').getBoundingClientRect().right<=innerWidth`,
    'serial action fits narrow screens');
  const minimalShot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(output,'desktop-recovery-minimal.png'), Buffer.from(minimalShot.data,'base64'));
  await evaluate(`$('desktop-open-serial').click()`);
  await until(`fixture.serialSelected && $('desktop-panel').hidden`, 'terminal shortcut');
  assert.ok(await evaluate(`!fixture.posts.some(post => post.url==='/api/desktop/configure' || post.url==='/api/session-send')`));
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440, height:1000, deviceScaleFactor:1, mobile:false});
  await evaluate(`fixture.usbRecovery=false; fixture.loginStage=''; fixture.connection={};
    fixture.openError='desktop-connection-refused'; $('b-desktop').click()`);
  await until("!$('desktop-error').hidden", 'ordinary connection failure');
  assert.ok(await evaluate("!fixture.componentReads && $('desktop-component').hidden"));
  await evaluate(`$('desktop-close').click(); fixture.owner=false; fixture.openError='desktop-component-missing'; $('b-desktop').click()`);
  await until(`$('desktop-component-status').textContent.includes('联系工位管理员')`, 'component guidance for a shared viewer');
  assert.ok(await evaluate("!fixture.componentReads && $('desktop-component-install').hidden && $('desktop-component-download').hidden"));
  await evaluate(`$('desktop-close').click(); fixture.owner=true; fixture.holdComponent=true; $('b-desktop').click()`);
  await until('typeof fixture.resumeComponent === "function"', 'hold component metadata');
  await evaluate(`$('desktop-close').click(); fixture.holdComponent=false; fixture.resumeComponent()`);
  await delay(80);
  assert.ok(await evaluate("$('desktop-component').hidden && $('desktop-component-download').hidden"));
  await evaluate("$('b-desktop').click()");
  await until("!$('desktop-component-download').hidden", 'remote desktop component download');
  assert.ok(await evaluate("$('desktop-component-install').hidden && $('desktop-component-digest').textContent === 'SHA-256 '+ '5'.repeat(64)"));
  assert.match(await evaluate("$('desktop-component-command').textContent"), /--desktop-archive .*desktop-1\.2\.3\.zip/);
  assert.equal(await evaluate("fixture.posts.filter(p=>p.url==='/api/components/desktop/install').length"), 0);
  await evaluate(`$('desktop-close').click(); fixture.localInstall=true; $('b-desktop').click()`);
  await until("!$('desktop-component-install').hidden && !$('desktop-component').hidden", 'local desktop component installation option');
  await evaluate("fixture.componentInstallPending=true; $('desktop-component-install').click(); $('desktop-component-install').click()");
  await until("fixture.componentReceiptReads === 1", 'separate component installation receipts');
  assert.ok(await evaluate("$('desktop-component-install').hidden && !$('desktop-component-status').textContent.includes('unrelated failure')"));
  await evaluate("fixture.componentInstallPending=false");
  await until("!$('desktop-component-reconnect').hidden", 'local desktop component installed');
  assert.deepEqual(await evaluate("fixture.posts.filter(p=>p.url==='/api/components/desktop/install').map(p=>p.body)"), [{version:'1.2.3'}]);
  await evaluate("fixture.openError=''; $('desktop-component-reconnect').click()");
  await until('fixture.sent.some(m=>m.type==="observed")', 'desktop after component installation');
  assert.ok(await evaluate("$('desktop-component').hidden"));
  await rpc('Page.reload');
  await until('window.fixture?.ready && !fixture.sockets.length', 'fresh fixture after component installation');
  await delay(400);
  await evaluate('fixture.posts.length=0; document.getElementById("b-desktop").click()');
  await until('fixture.sent.filter(m=>m.type==="observed").length>=4', 'real noVNC asynchronous image decoding');
  assert.deepEqual(await evaluate('Array.from(document.getElementById("desktop-image").getContext("2d").getImageData(600,350,1,1).data)'), [29,73,113,255]);
  await evaluate(`fixture.liveCanvas = $('desktop-image')`);
  assert.equal(await evaluate('fixture.sockets[0].protocol'), 'decklab-desktop-v1');
  assert.equal(await evaluate('document.getElementById("d-term").getClientRects().length'), 0);
  const box = await evaluate('JSON.parse(JSON.stringify(document.getElementById("desktop-image").getBoundingClientRect()))');
  const mouse = (type, x, y, extra = {}) => rpc('Input.dispatchMouseEvent', Object.assign({type, x, y}, extra));
  await mouse('mouseMoved', box.x+100, box.y+100);
  await mouse('mousePressed', box.x+100, box.y+100, {button: 'left', buttons: 1, clickCount: 1});
  await mouse('mouseMoved', box.x+180, box.y+150, {button: 'left', buttons: 1});
  await mouse('mouseReleased', box.x+180, box.y+150, {button: 'left', buttons: 0, clickCount: 1});
  await rpc('Input.dispatchKeyEvent', {type: 'keyDown', key: 'Control', code: 'ControlLeft', windowsVirtualKeyCode: 17, modifiers: 2});
  await rpc('Input.dispatchKeyEvent', {type: 'keyDown', key: 'a', code: 'KeyA', windowsVirtualKeyCode: 65, modifiers: 2});
  await rpc('Input.dispatchKeyEvent', {type: 'keyUp', key: 'a', code: 'KeyA', windowsVirtualKeyCode: 65, modifiers: 2});
  await rpc('Input.dispatchKeyEvent', {type: 'keyUp', key: 'Control', code: 'ControlLeft', windowsVirtualKeyCode: 17});
  await mouse('mouseWheel', box.x+180, box.y+150, {deltaY: 120, deltaX: 0});
  await delay(200);
  const inputs = await evaluate('fixture.sent.filter(m=>m.type==="input").map(m=>m.event)');
  assert.ok(inputs.some(e=>e.type==='pointer' && e.buttons===1));
  assert.ok(inputs.some(e=>e.type==='pointer' && e.buttons===0));
  assert.deepEqual(inputs.filter(e=>e.type==='key').map(e=>[e.code,e.down]), [['ControlLeft',true],['KeyA',true],['KeyA',false],['ControlLeft',false]]);
  assert.ok(inputs.some(e=>e.type==='wheel' && e.steps===3));
  for (const type of ['keyDown', 'keyUp']) {
    await rpc('Input.dispatchKeyEvent', {type, key:'Meta', code:'MetaLeft', location:1, windowsVirtualKeyCode:91});
  }
  await evaluate('document.getElementById("desktop-super").click()');
  await until('fixture.sent.filter(m=>m.event?.code==="MetaLeft").length===2','only the toolbar sends Win when the physical key is not captured');
  assert.deepEqual(await evaluate('fixture.sent.filter(m=>m.event?.code==="MetaLeft").map(m=>[m.event.keysym,m.event.down])'),
    [[0xffeb,true],[0xffeb,false]]);
  await evaluate('fixture.streams.at(-1).emit("background ssh\\r\\n"); window.dispatchEvent(new Event("resize"))');
  await rpc('Emulation.setDeviceMetricsOverride', {width: 1280, height: 900, deviceScaleFactor: 1, mobile: false});
  await delay(700);
  assert.equal(await evaluate('fixture.posts.filter(p=>p.url==="/api/session-resize").length'), 0, 'hidden SSH must not negotiate dimensions');
  assert.ok(await evaluate('Array.from({length:fixture.controller.current.term.buffer.active.length},(_,n)=>fixture.controller.current.term.buffer.active.getLine(n)?.translateToString()).join("\\n").includes("background ssh")'), 'hidden SSH output still parses');
  assert.equal(await evaluate('fixture.streams.length'), 1, 'desktop must not create another terminal reader');
  await until('!$("b-device-agent").hidden', 'device assistant available to configure');
  await evaluate(`$('desktop-float').click(); $('b-device-agent').click(); $('d-tabs').firstElementChild.click()`);
  await until('typeof window.markdownit === "function"', 'lazily loaded assistant renderer');
  assert.equal(requests.filter(route => route === markdownRoute).length, 1);
  assert.equal(await evaluate('$("device-agent-config").open && $("device-agent-send").disabled'), true);
  await evaluate(`$('device-agent-key').value='fixture-key'; $('device-agent-config-form').requestSubmit()`);
  await until('!$("device-agent-check").disabled && $("device-agent-key").value===""', 'model setup makes assistant ready without echoing key');
  assert.equal(await evaluate('fixture.posts.find(p=>p.url==="/api/device-agent/config").body.url'), 'https://model.example.test');
  await evaluate(`$('device-agent-config').open=false`);
  const coexist = `(() => { const p=$('desktop-panel').getBoundingClientRect(), a=$('device-agent').getBoundingClientRect();
    return !$('desktop-panel').hidden && $('d-term').getBoundingClientRect().height>0 && a.width>0 && a.height>0 &&
      p.width>0 && p.height>0 && (p.right<=a.left || p.bottom<=a.top); })()`;
  assert.equal(await evaluate(coexist), true, 'floating viewer, terminal and Agent stay visible side by side');
  const floatingPosition = await evaluate('$("desktop-panel").getBoundingClientRect().toJSON()');
  const grip = await evaluate('$("desktop-drag-handle").getBoundingClientRect().toJSON()');
  const dragInputs = await evaluate('fixture.sent.filter(m=>m.type==="input").length');
  await mouse('mousePressed', grip.x + 10, grip.y + 10, {button:'left', buttons:1, clickCount:1});
  await mouse('mouseMoved', grip.x - 55, grip.y - 55, {button:'left', buttons:1});
  await mouse('mouseReleased', grip.x - 55, grip.y - 55, {button:'left', buttons:0, clickCount:1});
  assert.ok(await evaluate('$("desktop-panel").getBoundingClientRect().top') < floatingPosition.top - 40,
    'drag moves the floating viewer off the terminal output');
  assert.equal(await evaluate('fixture.sent.filter(m=>m.type==="input").length'), dragInputs,
    'dragging the local header sends no remote input');
  const floatingShot = await rpc('Page.captureScreenshot', {format: 'png'});
  fs.writeFileSync(path.join(output, 'floating-agent.png'), Buffer.from(floatingShot.data, 'base64'));
  const sshFits = `fixture.posts.some(p=>p.url==="/api/session-resize" && p.body.sid==="ssh-fixture" &&
    p.body.cols===fixture.controller.current.term.cols && p.body.rows===Math.max(5,fixture.controller.current.term.rows))`;
  await rpc('Emulation.setDeviceMetricsOverride', {width: 430, height: 850, deviceScaleFactor: 1, mobile: false});
  try {
    await until(coexist, 'floating viewer and sidebar fit together on a narrow screen');
  } catch (error) {
    const geometry = await evaluate(`Object.fromEntries(['workspace','detail','desktop-panel','device-agent','d-term']
      .map(id => [id, $(id).getBoundingClientRect().toJSON()]))`);
    throw new Error(error.message + '\n' + JSON.stringify(geometry), {cause:error});
  }
  // The sidebar preserves the SSH grid. Close it while narrow and wait for
  // the new size before hiding the terminal. Equal grids are deduplicated.
  await evaluate(`$('device-agent-close').click(); fixture.posts.length=0`);
  await until(sshFits, 'narrow floating terminal geometry');
  const narrowCols = await evaluate('fixture.controller.current.term.cols');
  await evaluate(`$('desktop-float').click(); fixture.posts.length=0`);
  await rpc('Emulation.setDeviceMetricsOverride', {width: 1280, height: 900, deviceScaleFactor: 1, mobile: false});
  assert.equal(await evaluate('fixture.sockets.length'), 1, 'floating toggles reuse the current framebuffer stream');
  await evaluate('document.getElementById("desktop-close").click(); document.getElementById("b-desktop").click()');
  assert.equal(await evaluate('fixture.sockets.length'),1,'immediate same-task terminal→desktop return never creates a competing handshake');
  await until('document.getElementById("desktop-overlay").hidden','immediate same-page return after release observation');
  assert.equal(await evaluate(`$('desktop-image') === fixture.liveCanvas`), true,
    'closing and reopening a view of the same stream retains the painted canvas');
  await evaluate('document.getElementById("desktop-close").click()');
  await until(sshFits, 'terminal geometry restored');
  assert.equal(await evaluate('fixture.sockets.length'),1);
  assert.equal(await evaluate('fixture.sockets[0].readyState'),1,'same-page terminal view keeps the original desktop connection');
  assert.ok(await evaluate('fixture.controller.current.term.cols') > narrowCols, 'returning to SSH restores the wider terminal grid');
  await evaluate('fixture.select("serial"); document.getElementById("b-desktop").click()');
  await until('fixture.sockets.length===1 && document.getElementById("desktop-overlay").hidden', 'same desktop transport resumed for serial view');
  await evaluate(`fixture.posts.length=0; fixture.streams.at(-1).emit('background serial\\r\\n', {
    terminal_state:{managed:true,phase:'text',geometry:{cols:80,rows:24},revision:1,control_revision:1}});
    window.dispatchEvent(new Event('resize')); fixture.controller.syncSerialSize()`);
  await delay(700);
  assert.equal(await evaluate('fixture.posts.filter(p=>p.url==="/api/session-resize").length'), 0, 'hidden serial output must not request presentation geometry');
  await evaluate('document.getElementById("desktop-close").click(); fixture.streams.at(-1).emit("foreground serial\\r\\n", {terminal_state:{managed:true,phase:"text",geometry:{cols:80,rows:24},revision:2,control_revision:1}})');
  await until('fixture.posts.some(p=>p.url==="/api/session-resize" && p.body.presentation)', 'visible serial resumes presentation negotiation');
  await evaluate('document.getElementById("b-desktop").click()');
  await until('fixture.sockets.length===1 && document.getElementById("desktop-overlay").hidden', 'same desktop transport resumed after terminal');
  await evaluate('document.getElementById("desktop-image").focus()');
  const readButton = await evaluate('JSON.parse(JSON.stringify(document.getElementById("desktop-clipboard-toggle").getBoundingClientRect()))');
  const beforeRead = await evaluate('fixture.sent.filter(m=>m.event?.type==="clipboard-read").length');
  await mouse('mousePressed', readButton.x+readButton.width/2, readButton.y+readButton.height/2, {button:'left',buttons:1,clickCount:1});
  await mouse('mouseReleased', readButton.x+readButton.width/2, readButton.y+readButton.height/2, {button:'left',buttons:0,clickCount:1});
  await until('document.getElementById("desktop-text").value==="Remote fixture text"', 'explicit remote clipboard fallback');
  assert.equal(await evaluate('fixture.sent.filter(m=>m.event?.type==="clipboard-read").length'),beforeRead+1);
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.equal(await evaluate('document.getElementById("desktop-status").textContent'), 'Remote clipboard read');
  assert.equal(await evaluate('document.getElementById("desktop-close").textContent'), 'Hide desktop');
  await evaluate('DeckLabI18n.setLocale("zh-CN"); document.getElementById("desktop-clipboard-toggle").click(); document.getElementById("desktop-image").focus()');
  await until('document.getElementById("desktop-overlay").hidden', 'canvas is writable again');
  const permission = {origin:await evaluate('location.origin'), permissions:['clipboardReadWrite','clipboardSanitizedWrite']};
  await rpc('Browser.grantPermissions',permission);
  async function shortcut(letter) {
    const code = 'Key'+letter.toUpperCase(), windowsVirtualKeyCode = letter.toUpperCase().charCodeAt(0);
    await rpc('Input.dispatchKeyEvent', {type:'keyDown',key:'Control',code:'ControlLeft',windowsVirtualKeyCode:17,modifiers:2});
    for (const type of ['keyDown','keyUp']) await rpc('Input.dispatchKeyEvent',{type,key:letter,code,windowsVirtualKeyCode,modifiers:2});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp',key:'Control',code:'ControlLeft',windowsVirtualKeyCode:17});
  }
  await evaluate('navigator.clipboard.writeText("中文粘贴 😀").then(() => true)');
  await shortcut('v');
  await until('fixture.sent.some(m=>m.event?.code==="KeyV" && m.event?.down===false)', 'native browser paste gesture');
  assert.deepEqual(await evaluate('fixture.sent.filter(m=>m.event?.type==="clipboard").map(m=>m.event.text)'), ['中文粘贴 😀']);
  const ordered = await evaluate('fixture.sent.filter(m=>m.event?.type==="clipboard" || m.event?.code==="KeyV").map(m=>m.event.type)');
  assert.deepEqual(ordered, ['clipboard','key','key']);
  await shortcut('c');
  await until('document.getElementById("desktop-status").textContent==="文本已复制到本机剪贴板"', 'Ctrl+C writes to local clipboard');
  assert.equal(await evaluate('navigator.clipboard.readText()'), 'Remote fixture text');
  assert.equal(await evaluate('document.getElementById("desktop-clipboard").hidden'),true);
  await evaluate('window.nativeClipboard = navigator.clipboard; nativeClipboard.writeText("before fallback")');
  await evaluate('Object.defineProperty(navigator,"clipboard",{value:undefined,configurable:true})');
  await shortcut('c');
  await until('document.getElementById("desktop-status").textContent==="文本已复制到本机剪贴板"', 'copy fallback without Clipboard API');
  assert.equal(await evaluate('nativeClipboard.readText()'), 'Remote fixture text');
  await evaluate('document.getElementById("desktop-clipboard-toggle").click()');
  await until('!document.getElementById("desktop-copy-local").disabled', 'remote text can be copied from panel');
  await evaluate('document.getElementById("desktop-drag-copy").click(); document.getElementById("desktop-clipboard-toggle").click()');
  const dragBox = await evaluate('document.getElementById("desktop-image").getBoundingClientRect().toJSON()');
  const dragStart = await evaluate('fixture.sent.length');
  await mouse('mousePressed', dragBox.x+50, dragBox.y+60, {button:'left',buttons:1,clickCount:1});
  await mouse('mouseReleased', dragBox.x+51, dragBox.y+60, {button:'left',buttons:0,clickCount:1});
  await until('fixture.sent.slice('+dragStart+').some(m=>m.event?.type==="pointer" && !m.event.buttons)','ordinary click released');
  assert.equal(await evaluate('fixture.sent.slice('+dragStart+').some(m=>m.event?.type==="key" || m.event?.type==="clipboard-read")'), false);
  await mouse('mousePressed', dragBox.x+80, dragBox.y+60, {button:'left',buttons:1,clickCount:1});
  await mouse('mouseMoved', dragBox.x+160, dragBox.y+60, {button:'left',buttons:1});
  await mouse('mouseReleased', dragBox.x+160, dragBox.y+60, {button:'left',buttons:0,clickCount:1});
  await until('fixture.sent.slice('+dragStart+').some(m=>m.event?.type==="clipboard-read") && document.getElementById("desktop-status").textContent==="文本已复制到本机剪贴板"', 'drag copies terminal text with no native Clipboard API');
  const dragEvents = await evaluate('fixture.sent.slice('+dragStart+').filter(m=>m.event).map(m=>m.event)');
  assert.deepEqual(dragEvents.filter(e=>e.type==='key').map(e=>[e.code,e.down]), [
    ['ControlLeft',true],['ShiftLeft',true],['KeyC',true],['KeyC',false],['ShiftLeft',false],['ControlLeft',false]]);
  assert.ok(dragEvents.findIndex(e=>e.type==='pointer' && e.buttons===0) < dragEvents.findIndex(e=>e.type==='key'));
  assert.equal(await evaluate('document.activeElement.id'),'desktop-image');
  await evaluate('document.getElementById("desktop-clipboard-toggle").click()');
  await until('!document.getElementById("desktop-copy-local").disabled','clipboard is available after drag');
  await evaluate('document.getElementById("desktop-copy-local").click()');
  assert.equal(await evaluate('nativeClipboard.readText()'), 'Remote fixture text');
  await evaluate('document.getElementById("desktop-paste-submit").click()');
  await until('document.activeElement.id==="desktop-paste-text"', 'focus native paste field on HTTP fallback');
  await evaluate('document.getElementById("desktop-paste-text").value="面板文本"; document.getElementById("desktop-paste-text").dispatchEvent(new Event("input",{bubbles:true})); document.getElementById("desktop-paste-submit").click()');
  await until('fixture.sent.some(m=>m.event?.type==="clipboard" && m.event.text==="面板文本")', 'paste edited panel text');
  await evaluate('document.getElementById("desktop-clipboard-toggle").click()');
  await evaluate('delete navigator.clipboard');
  await evaluate('document.getElementById("desktop-fullscreen").click()');
  await until('document.fullscreenElement===document.getElementById("desktop-panel")', 'true fullscreen');
  await evaluate('document.exitFullscreen()');
  await evaluate('document.getElementById("desktop-scale").value="2"; document.getElementById("desktop-scale").dispatchEvent(new Event("change"))');
  const zoom = await evaluate('({canvas:document.getElementById("desktop-image").getBoundingClientRect().left,viewport:document.getElementById("desktop-screen").getBoundingClientRect().left,scroll:document.getElementById("desktop-screen").scrollWidth,width:document.getElementById("desktop-screen").clientWidth})');
  assert.ok(zoom.canvas >= zoom.viewport && zoom.scroll > zoom.width, 'zoomed display starts inside its scrollable viewport');
  await evaluate('document.getElementById("desktop-scale").value="fit"; document.getElementById("desktop-scale").dispatchEvent(new Event("change"))');
  for (const [name, width, height, dark] of [['light',1280,900,false],['dark',1280,900,true],['mobile',390,844,false]]) {
    await evaluate('DeckLabI18n.setLocale(' + JSON.stringify(name === 'mobile' ? 'en' : 'zh-CN') + ')');
    await rpc('Emulation.setDeviceMetricsOverride', {width, height, deviceScaleFactor: 1, mobile: false});
    await rpc('Emulation.setEmulatedMedia', {features:[{name:'prefers-color-scheme',value:dark?'dark':'light'}]});
    await delay(150);
    const layout = await evaluate('({width:document.documentElement.clientWidth,scroll:document.documentElement.scrollWidth,screen:document.getElementById("desktop-screen").getBoundingClientRect().height})');
    assert.ok(layout.scroll <= layout.width+1, name + ' must not overflow the page'); assert.ok(layout.screen >= 150, name + ' keeps a usable display');
    if (name === 'mobile') {
      await evaluate('document.getElementById("desktop-clipboard-toggle").scrollIntoView({block:"nearest"})');
      assert.ok(await evaluate('document.getElementById("desktop-clipboard-toggle").getBoundingClientRect().bottom <= innerHeight'), 'mobile clipboard remains reachable through panel scrolling');
    }
    const shot = await rpc('Page.captureScreenshot', {format: 'png'}); fs.writeFileSync(path.join(output,name+'.png'), Buffer.from(shot.data,'base64'));
  }
  await evaluate('DeckLabI18n.setLocale("zh-CN"); fixture.desktop.close(); fixture.configured=false; fixture.osFamily="debian"; fixture.desktop.refresh(null);fixture.desktop.refresh(fixture.controller.current)');
  await until('!document.getElementById("b-desktop").hidden', 'unconfigured desktop entry remains visible');
  await evaluate('document.getElementById("b-desktop").click()');
  await until('document.getElementById("desktop-services").options.length===3 && !document.getElementById("desktop-detect").disabled', 'automatic VNC and RDP discovery');
  assert.equal(await evaluate('document.getElementById("desktop-connection").hidden'),false);
  assert.equal(await evaluate('document.getElementById("desktop-rdp-help").hidden'),false);
  assert.equal(await evaluate('document.getElementById("desktop-user").value'),'rdp');
  assert.equal(await evaluate('document.getElementById("desktop-password").value'),'');
  await evaluate('document.getElementById("desktop-port").value="3390";document.getElementById("desktop-port").dispatchEvent(new Event("input"))');
  assert.equal(await evaluate('document.getElementById("desktop-user").value'),'');
  const credentialsCommand = 'sudo grdctl --system status --show-credentials';
  assert.equal(await evaluate('document.querySelector("#desktop-rdp-help code").textContent'),credentialsCommand);
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.ok(await evaluate('document.getElementById("desktop-rdp-help").textContent.includes("Current user")'));
  assert.equal(await evaluate('document.querySelector("#desktop-rdp-help code").textContent'),credentialsCommand);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  const beforeConfigure=await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/configure").length');
  await evaluate('document.getElementById("desktop-services").value="rdp-found";document.getElementById("desktop-services").dispatchEvent(new Event("change"));document.getElementById("desktop-password").value="fixture-only-password";document.getElementById("desktop-password").dispatchEvent(new Event("input"))');
  assert.equal(await evaluate('document.getElementById("desktop-certificate-policy").value'),'accept');
  assert.equal(await evaluate('document.getElementById("desktop-pin-field").hidden'),true);
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/configure").length'),beforeConfigure,'detecting a fingerprint never saves trust or connects by itself');
  for (const [name,width,height] of [['setup-desktop',1280,900],['setup-mobile',390,844]]) {
    await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false});await delay(80);
    assert.ok(await evaluate('document.documentElement.scrollWidth<=document.documentElement.clientWidth+1'),name+' setup fits');
    if (name === 'setup-mobile') {
      await evaluate('document.getElementById("desktop-save-connect").scrollIntoView({block:"nearest"})');
      const savePosition = await evaluate('({bottom:document.getElementById("desktop-save-connect").getBoundingClientRect().bottom, height:innerHeight})');
      assert.ok(savePosition.bottom <= savePosition.height + 1, 'mobile connection submit remains reachable: ' + JSON.stringify(savePosition));
    }
    const shot=await rpc('Page.captureScreenshot',{format:'png'});fs.writeFileSync(path.join(output,name+'.png'),Buffer.from(shot.data,'base64'));
  }
  await evaluate('document.getElementById("desktop-connection").requestSubmit()');
  await until('fixture.sockets.length===2 && document.getElementById("desktop-overlay").hidden','save RDP settings and connect through existing viewer');
  assert.equal(await evaluate(`!fixture.liveCanvas.isConnected && $('desktop-image') !== fixture.liveCanvas`), true,
    'a new connection uses a fresh canvas isolated from pending draws on the old stream');
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/configure").at(-1).body.provider'),'rdp');
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/configure").at(-1).body.certificate_policy'),'accept');
  assert.equal(await evaluate('document.getElementById("desktop-password").value'),'');
  await evaluate('fixture.desktop.close();fixture.configured=false;fixture.connection={};fixture.discovered=[];fixture.desktop.refresh(null);fixture.desktop.refresh(fixture.controller.current);document.getElementById("b-desktop").click()');
  await until('!document.getElementById("desktop-connection").hidden && document.getElementById("desktop-detect-status").textContent.includes("未发现")','manual fallback with no detected server');
  await evaluate('document.getElementById("desktop-protocol").value="vnc";document.getElementById("desktop-protocol").dispatchEvent(new Event("change"));document.getElementById("desktop-host").value="192.0.2.89";document.getElementById("desktop-host").dispatchEvent(new Event("input"));document.getElementById("desktop-port").value="5905";document.getElementById("desktop-port").dispatchEvent(new Event("input"));document.getElementById("desktop-connection").requestSubmit()');
  await until('fixture.sockets.length===3 && document.getElementById("desktop-overlay").hidden','manual VNC connects through same viewer');
  assert.equal(await evaluate('document.getElementById("desktop-rdp-help").hidden'),true);
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/configure").at(-1).body.provider'),'vnc');
  {
    await evaluate(`fixture.desktop.close(); fixture.configured=false; fixture.connection={};
      fixture.osFamily='bianbu'; fixture.desktop.refresh(null); fixture.desktop.refresh(fixture.controller.current); $('b-desktop').click()`);
    await until("!$('desktop-connection').hidden", 'USB connection editor');
    assert.deepEqual(await evaluate("Array.from($('desktop-protocol').options, option => option.value)"),
      ['usb', 'rdp', 'vnc']);
    assert.equal(await evaluate("$('desktop-protocol').value"), 'usb');
    assert.ok(await evaluate("$('desktop-stock-help').textContent.includes('WayVNC') && $('desktop-stock-help').textContent.includes('RDP')"));
    const autoShot = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(output,'desktop-auto-usb.png'), Buffer.from(autoShot.data,'base64'));
    assert.equal(await evaluate("$('desktop-agent').checked"), true, 'new USB settings allow authorized agents by default');
    assert.ok(await evaluate("$('desktop-host-field').hidden && $('desktop-port-field').hidden && $('desktop-user-field').hidden && $('desktop-password-field').hidden && $('desktop-detect').hidden"));
    const sockets = await evaluate('fixture.sockets.length');
    await evaluate("$('desktop-connection').requestSubmit()");
    await until('fixture.sockets.length === ' + (sockets + 1) + " && $('desktop-overlay').hidden", 'USB configuration loads the desktop view');
    assert.deepEqual(await evaluate(`fixture.posts.filter(x=>x.url==='/api/desktop/configure').at(-1).body`), {
      key:'fixture', serial:'FIXTURE-SN', client_id:'fixture-page', revision:'fixture-revision',
      provider:'vnc', transport:'usb', allow_agent:true,
    });
    assert.ok(await evaluate("$('desktop-meta').textContent.includes('WayVNC（USB）')"));
    const closed = await evaluate("fixture.posts.filter(x=>x.url==='/api/desktop/close').length");
    const saves = await evaluate("fixture.posts.filter(x=>x.url==='/api/desktop/configure').length");
    await evaluate("fixture.detectedProvider='rdp'; $('desktop-refresh').click()");
    await until('fixture.sockets.length === ' + (sockets + 2) + " && $('desktop-overlay').hidden", 'USB session changes to GNOME RDP on reconnect');
    assert.equal(await evaluate("fixture.posts.filter(x=>x.url==='/api/desktop/close').length"), closed + 1);
    assert.ok(await evaluate("$('desktop-meta').textContent.includes('RDP（USB）')"));
    for (const [saved, current, label] of [['rdp','vnc','WayVNC（USB）'], ['vnc','rdp','RDP（USB）']]) {
      await evaluate(`fixture.desktop.close(); fixture.quick=true;
        fixture.connection={transport:'usb',provider:'${saved}'}; fixture.detectedProvider='${current}';
        fixture.desktop.refresh(null); fixture.desktop.refresh(fixture.controller.current)`);
      const start = await evaluate('fixture.posts.length');
      await evaluate("$('b-desktop').click()");
      await until(`$('desktop-overlay').hidden && $('desktop-meta').textContent.includes('${label}')`, 'one click connects the detected USB protocol');
      assert.deepEqual(await evaluate(`fixture.posts.slice(${start}).filter(p=>p.url.startsWith('/api/desktop/')).map(p=>p.url)`),
        ['/api/desktop/quick-open']);
      assert.ok(await evaluate("$('desktop-recovery').hidden && $('desktop-connection').hidden"));
    }
    assert.equal(await evaluate("fixture.posts.filter(x=>x.url==='/api/desktop/configure').length"), saves);
    await evaluate("fixture.quick=false; fixture.detectedProvider=''");
  }
  const discoveryCount=await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/discover").length');
  await evaluate('fixture.desktop.close();fixture.configured=false;fixture.connection={};fixture.osFamily="buildroot";fixture.desktop.refresh(null);fixture.desktop.refresh(fixture.controller.current);document.getElementById("b-desktop").click()');
  await until('!document.getElementById("desktop-stock-help").hidden','Buildroot desktop capability hint');
  assert.equal(await evaluate('document.getElementById("desktop-user").value'),'');
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url==="/api/desktop/discover").length'),discoveryCount);
  const beforePreview = await evaluate('fixture.posts.filter(x=>x.url.startsWith("/api/desktop/")).length');
  const terminalGrid = '(({cols, rows}) => [cols, rows])(fixture.controller.current.term)';
  const spectatorGrid = await evaluate(terminalGrid);
  await evaluate("$('b-desktop-observe').click()");
  await until('fixture.previews.length===1 && !$("desktop-preview").hidden', 'preview waits without opening a session');
  assert.deepEqual(await evaluate('fixture.previews[0]'), {key:'fixture',serial:'FIXTURE-SN',connection_id:'fixture-board-link'});
  assert.equal(await evaluate('$("desktop-preview-image").hidden'), true);
  await evaluate('fixture.previewLive=true; $("b-device-agent").click()');
  await until('$("desktop-preview-image").naturalWidth===640 && !$("desktop-preview-image").hidden', 'read-only Agent framebuffer displayed');
  const previewFrame = await evaluate('$("desktop-preview-image").src');
  await evaluate('fixture.previewLive=false; fixture.previewBusy=true');
  await until('$("desktop-preview-status").textContent.includes("获取下一帧")', 'busy spectator keeps its last frame');
  assert.equal(await evaluate('$("desktop-preview-image").hidden'), false);
  assert.equal(await evaluate('$("desktop-preview-image").src'), previewFrame);
  await evaluate('fixture.previewBusy=false');
  await until('$("desktop-preview-status").textContent.includes("会话恢复")', 'in-between sessions keep the last frame');
  assert.equal(await evaluate('$("desktop-preview-image").src'), previewFrame);
  await evaluate(`fixture.previewLive=true;
    fixture.previewDecode = fixture.previewPng = picture(800,500,'#ad490f','Next Agent frame');
    fixture.previewPaints=[];
    fixture.previewMutations=new MutationObserver(() => {
      const image=$('desktop-preview-image');
      fixture.previewPaints.push(!!image && !image.hidden && !!image.getAttribute('src'));
    });
    fixture.previewMutations.observe($('desktop-preview'), {subtree:true,childList:true,
      attributes:true,attributeFilter:['hidden','src']});`);
  await until('!!fixture.finishPreviewDecode', 'the next spectator frame has decoded offscreen');
  await evaluate('new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))');
  assert.equal(await evaluate('$("desktop-preview-image").src'), previewFrame);
  assert.equal(await evaluate('$("desktop-preview-image").hidden'), false);
  await evaluate('fixture.finishPreviewDecode()');
  await until('$("desktop-preview-image").naturalWidth===800 && !$("desktop-preview-image").hidden',
    'decoded frame replaces its predecessor');
  assert.ok(await evaluate('fixture.previewPaints.length>0 && fixture.previewPaints.every(Boolean)'),
    'the spectator image is never cleared during a successful frame swap');
  await evaluate('fixture.previewMutations.disconnect()');

  await evaluate('fixture.holdNextPreview=true; fixture.previewError="stale permission response"');
  await until('fixture.previewHolds.length===1', 'hold a permission response from the old spectator');
  await evaluate(`$('desktop-close').click(); fixture.previewError=null;
    fixture.previewPng=picture(720,450,'#276946','Reopened Agent frame'); $('b-desktop-observe').click();`);
  await until('$("desktop-preview-image").naturalWidth===720 && !$("desktop-preview-image").hidden', 'reopened spectator frame');
  const reopenedAt = await evaluate('fixture.previews.length');
  const reopenedFrame = await evaluate('$("desktop-preview-image").src');
  assert.equal(await evaluate('fixture.previewHolds[0].signal?.aborted'), true);
  await evaluate('fixture.holdNextPreview=true; fixture.previewHolds.shift().finish()');
  await until('fixture.previewHolds.length===1', 'only the reopened spectator starts another poll');
  assert.equal(await evaluate('fixture.previews.length'), reopenedAt + 1);
  await delay(1100);
  assert.equal(await evaluate('fixture.previews.length'), reopenedAt + 1,
    'a stale observer cannot restart and a current poll does not overlap');
  assert.deepEqual(await evaluate('[$("desktop-preview-image").src, $("desktop-preview-image").hidden]'), [reopenedFrame, false],
    'late permission loss from the old spectator does not clear the reopened image');
  await evaluate('fixture.previewError="fixture preview denied"; fixture.previewHolds.shift().finish()');
  await until('$("desktop-preview-status").textContent==="fixture preview denied"', 'current spectator loses permission');
  assert.ok(await evaluate('$("desktop-preview-image").hidden && !$("desktop-preview-image").hasAttribute("src")'));
  await evaluate(`$('desktop-close').click(); fixture.previewError=null;`);
  await until('fixture.controller.current.term.element.contains(document.activeElement)',
    'closing the floating spectator restores terminal focus');
  assert.deepEqual(await evaluate(terminalGrid), spectatorGrid);
  await evaluate("$('b-desktop-observe').click()");
  await until('$("desktop-preview-image").naturalWidth===720 && !$("desktop-preview-image").hidden',
    'spectator opens after permission is restored');

  await evaluate('DeckLabDeviceAgent.openArchive("fixture-replay")');
  await until('!!document.querySelector(".device-agent-replay-link")', 'visual replay fixture loaded');
  await evaluate('document.querySelector(".device-agent-replay-link").click()');
  const replayPixel = 'Array.from($("device-agent-replay-image").getContext("2d").getImageData(1,1,1,1).data)';
  await until('!$("device-agent-replay-image").hidden && !!fixture.releaseReplayFrame', 'next frame is requested ahead of navigation');
  assert.deepEqual(await evaluate('fixture.replayFetches'), ['before','after']);
  assert.equal(await evaluate('$("device-agent-replay-seek").max'), '1');
  assert.equal(await evaluate('$("device-agent-replay-event-list").children.length'), 6);
  assert.deepEqual(await evaluate(replayPixel), [18,52,86,255]);
  await evaluate('$("device-agent-replay-next").click()');
  assert.equal(await evaluate('$("device-agent-replay-image").hidden'), false);
  assert.equal(await evaluate('$("device-agent-replay-decision").textContent'), 'click before');
  assert.deepEqual(await evaluate(replayPixel), [18,52,86,255]);
  await evaluate('fixture.releaseReplayFrame()');
  await until('$("device-agent-replay-decision").textContent==="frame after"', 'frame and decision switch together');
  assert.deepEqual(await evaluate(replayPixel), [173,73,15,255]);
  assert.equal(await evaluate('$("device-agent-replay-event-list").children.length'), 2);
  assert.deepEqual(await evaluate('fixture.replayFetches'), ['before','after']);
  await evaluate('$("device-agent-replay-play").click()');
  await until('$("device-agent-replay-position").textContent==="1 / 2"', 'play starts at the first frame');
  await until('$("device-agent-replay-position").textContent==="2 / 2" && $("device-agent-replay-play").textContent==="播放"',
    'play advances directly to the second frame and stops');
  await evaluate('$("device-agent-replay").close()');
  await evaluate('DeckLabDeviceAgent.openArchive("fixture-growing")');
  await until('$("device-agent-log").textContent.includes("First case") && fixture.growingArchiveReads===1',
    'first graphical result is visible during the gap before the next case');
  await until('$("device-agent-log").textContent.includes("Next case")',
    'an open graphical run discovers the next case even though the previous turn is complete');
  await delay(1000);
  assert.equal(await evaluate('fixture.growingArchiveReads'), 2, 'a completed run stops polling');
  const beforeRecovery = await evaluate('fixture.posts.length');
  await evaluate('DeckLabDeviceAgent.openArchive("fixture-interrupted")');
  await until('$("device-agent-log").textContent.includes("Worker unreachable")', 'worker outage is reported');
  await delay(1100);
  assert.equal(await evaluate('fixture.interruptedReads'), 2, 'an unreachable worker is not polled repeatedly');
  await evaluate('$("device-agent-close").click(); $("b-device-agent").click()');
  await until('$("device-agent-log").textContent.includes("结果待核对")', 'reopening reads the original interrupted run');
  assert.ok(await evaluate('$("device-agent-log").textContent.includes("Original action")'));
  assert.ok(await evaluate('$("device-agent-log").textContent.includes("Partial output")'));
  await delay(1100);
  assert.deepEqual(await evaluate('[fixture.interruptedReads,fixture.posts.length]'), [3,beforeRecovery],
    'reopening reads once and never starts a second run');
  await evaluate('fixture.directory={reads:0}');
  const directoryStates = async () => {
    await evaluate('$("device-agent-history-toggle").click()');
    await until('$("device-agent-chat-list").children.length===2', 'the assistant directory reloads');
    return evaluate(`[...$("device-agent-chat-list").children].map(row =>
      row.querySelector('small').textContent.split(' · ').pop())`);
  };
  assert.deepEqual(await directoryStates(), ['结果待核对','运行中'],
    'a stale directory cannot mark an interrupted suite as running or change an unrelated chat');
  await evaluate('$("device-agent-chat-list").lastElementChild.click()');
  await until('$("device-agent-log").textContent.includes("No confirmation")', 'another chat is unavailable');
  assert.deepEqual(await directoryStates(), ['结果待核对','运行中'], 'an outage does not prove interruption');
  assert.deepEqual(await evaluate('[fixture.directory.reads,fixture.interruptedReads,fixture.posts.length]'),
    [3,3,beforeRecovery], 'two directory reads and one selected chat need no extra probes or submissions');
  for (const change of [{principal:'another'}, {target:'Another'}, {updated:801,started:801}]) {
    await evaluate(`fixture.directory.changed=${JSON.stringify(change)}; $("device-agent-chat-list").firstElementChild.click()`);
    await until('$("device-agent-log").textContent.includes("结果待核对")', 'the original detail confirms interruption');
    assert.deepEqual(await directoryStates(), ['运行中','运行中'], 'a different owner, device or turn remains unchanged');
  }
  await evaluate('fixture.delayInterruption=true; fixture.directory.changed={}; $("device-agent-chat-list").firstElementChild.click()');
  await until('!!fixture.resumeInterruption', 'an older chat read is pending');
  await evaluate('DeckLabDeviceAgent.openArchive("other"); fixture.resumeInterruption()');
  await until('$("device-agent-log").textContent.includes("No confirmation")', 'the selected chat supersedes the delayed read');
  assert.deepEqual(await directoryStates(), ['运行中','运行中'], 'a delayed reply cannot restore a discarded marker');
  await evaluate('DeckLabDeviceAgent.openArchive("fixture-stream")');
  await until('document.querySelector(".device-agent-markdown strong")?.textContent==="partial"',
    'the assistant renders partial Markdown before completion');
  assert.equal(await evaluate('!!document.querySelector(".device-agent-user b")'), false);
  await evaluate(`fixture.streamTurn=document.querySelector('.device-agent-turn');
    fixture.streamTrace=fixture.streamTurn.querySelector('.device-agent-trace');
    fixture.streamTrace.querySelector('summary').click()`);
  await until('!fixture.streamTrace.open', 'a running turn can collapse its trace');
  await evaluate('fixture.finishStream=true');
  await until('document.querySelector(".device-agent-markdown h2")?.textContent==="Result"',
    'the stored final reply replaces the streamed preview');
  assert.equal(await evaluate('!!document.querySelector(".device-agent-markdown img, .device-agent-markdown em")'), false,
    'model Markdown cannot load external images or inject raw HTML');
  assert.equal(await evaluate(`fixture.streamTurn===document.querySelector('.device-agent-turn') &&
    fixture.streamTrace===document.querySelector('.device-agent-trace') && !fixture.streamTrace.open`), true,
  'a streamed update keeps the existing turn and its collapsed trace');
  assert.equal(await evaluate(coexist), true);
  assert.equal(await evaluate('$("desktop-input-tools").hidden'), true);
  assert.equal(await evaluate('fixture.posts.filter(x=>x.url.startsWith("/api/desktop/")).length'), beforePreview,
    'preview does not create a competing desktop session');
  await evaluate('fixture.holdNextPreview=true; fixture.previewPng=picture(960,600,"#81521e","Previous board")');
  await until('fixture.previewHolds.length===1', 'hold a frame from the previous board');
  await evaluate('fixture.controller.current.connectionId="fixture-replacement"; fixture.desktop.refresh(fixture.controller.current)');
  await until('$("desktop-panel").hidden && !$("desktop-preview-image").hasAttribute("src")', 'preview clears on board replacement');
  assert.equal(await evaluate('fixture.previewHolds[0].signal?.aborted'), true);
  await evaluate(`fixture.previewPng=picture(820,512,'#2e6b74','Replacement board'); $('b-desktop-observe').click()`);
  await until('$("desktop-preview-image").naturalWidth===820 && !$("desktop-preview-image").hidden', 'replacement board spectator frame');
  const replacementFrame = await evaluate('$("desktop-preview-image").src');
  await evaluate('fixture.previewHolds.shift().finish(); new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))');
  assert.deepEqual(await evaluate('[$("desktop-preview-image").src, $("desktop-preview-image").hidden]'), [replacementFrame, false],
    'a late frame for the previous attachment does not replace the new frame');
  assert.equal(await evaluate('fixture.previews.at(-1).connection_id'), 'fixture-replacement');
  await evaluate("$('desktop-close').click()");
  console.log('Read-only spectator frame swap, permission, re-entry, attachment scope and terminal restoration passed');
  await rpc('Page.reload');
  await until('window.fixture?.ready && !fixture.sockets.length', 'fresh read-only stream fixture');
  await evaluate(`fixture.viewOnly = true; $('b-desktop').click()`);
  await until(`$('desktop-image').getAttribute('aria-label') === '只读远程桌面'
    && fixture.sent.some(message => message.type === 'observed')`, 'observed frames in the read-only stream');
  assert.equal(await evaluate(`$('desktop-super') === null && $('desktop-clipboard-toggle') === null`), true);
  await evaluate(`DeckLabI18n.setLocale('en'); $('desktop-image').focus()`);
  await until(`$('desktop-image').getAttribute('aria-label') === 'Read-only remote desktop'`,
    'read-only canvas label persists through rerender and changes language');
  await rpc('Input.dispatchKeyEvent', {type:'keyDown', key:'a', code:'KeyA'});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp', key:'a', code:'KeyA'});
  assert.equal(await evaluate('fixture.sockets[0].inputs.length'), 0, 'the read-only canvas cannot send keyboard input');
  await evaluate(`fixture.viewOnly = false; $('desktop-refresh').click()`);
  await until(`fixture.sockets.length === 2 && $('desktop-super') && $('desktop-overlay').hidden &&
    $('desktop-image').getAttribute('aria-label') === 'Remote desktop; click the display to use mouse and keyboard'`,
    'reconnecting a writable stream updates the canvas label and restores controls');
  console.log('Read-only live canvas, language changes, and writable reconnect passed');
  assert.equal(requests.filter(r=>r.startsWith('/api/desktop/frame')).length,0, 'viewer must never poll screenshots');
  assert.ok(requests.includes('/vendor/novnc/core/display.js') && requests.includes('/vendor/novnc/core/input/keyboard.js'));
  const plain = address.replace('127.0.0.1', 'desktop.test');
  await rpc('Page.navigate',{url:plain});
  await until('location.origin==='+JSON.stringify(plain)+' && window.fixture?.ready', 'plain HTTP desktop fixture');
  assert.equal(await evaluate('isSecureContext'), false);
  await evaluate('document.getElementById("b-desktop").click()');
  await until('fixture.sent.some(m=>m.type==="observed")', 'plain HTTP desktop');
  await evaluate('document.getElementById("desktop-fullscreen").click()');
  await until('document.fullscreenElement && !document.getElementById("desktop-system-key-hint").hidden && document.getElementById("desktop-system-key-hint").textContent.includes("HTTP")','plain HTTP fullscreen explains the system key limitation');
  await evaluate('document.getElementById("desktop-f8-super").click(); document.getElementById("desktop-image").focus()');
  for (const type of ['keyDown','keyUp']) await rpc('Input.dispatchKeyEvent',{type,key:'F8',code:'F8',windowsVirtualKeyCode:119});
  await until('fixture.sent.filter(m=>m.event?.code==="MetaLeft").length===2','F8 reaches remote as one Win press and release on HTTP');
  await evaluate('document.getElementById("desktop-drag-copy").click()');
  const plainBox = await evaluate('document.getElementById("desktop-image").getBoundingClientRect().toJSON()');
  await mouse('mousePressed',plainBox.x+22,plainBox.y+50,{button:'left',buttons:1,clickCount:1});
  await mouse('mouseMoved',plainBox.x+130,plainBox.y+50,{button:'left',buttons:1});
  await mouse('mouseReleased',plainBox.x+130,plainBox.y+50,{button:'left',buttons:0,clickCount:1});
  await until('document.getElementById("desktop-status").textContent==="文本已复制到本机剪贴板" || document.activeElement.id==="desktop-text"', 'HTTP fullscreen drag delivers a copy or selected text ready to copy');
  assert.equal(await evaluate('document.getElementById("desktop-text").value'),'Remote fixture text');
  assert.deepEqual(errors, []);
  console.log('Real Chromium noVNC display/input + hidden terminal resize tests passed');
})().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{
  if (ws) ws.close(); await stopBrowser(chrome); await new Promise(resolve=>server.close(resolve));
  // Chromium subprocesses may finish writing after the browser process exits.
  await fs.promises.rm(profile,{recursive:true,force:true,maxRetries:10,retryDelay:100});
});
