'use strict';
// Real Vim, local PTYs, two real browser tabs; never connects to a board.
// Run with --ime for the CJK composition scenarios. DECKLAB_TEST_TERMINAL_WORKER
// substitutes a local test worker. DECKLAB_TERMINAL_GO_WORKER tests normal selection.
// DECKLAB_TEST_TERMINAL_RECEIPT saves the evidence.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {startStationFixture} = require('./browser_station_fixture');
const {createHash} = require('node:crypto');
const {launchBrowser, stopBrowser} = require('./browser_launch');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-shared-browser-'));
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
const root = path.resolve(__dirname, '..');
let fixture, chrome, geometryFile, worker, sockets = [];
const imeChecks = [];
async function wait(check, label) {
  for (let n = 0; n < 120; n++) { if (await check()) return; await delay(50); }
  throw new Error('Timed out: ' + label);
}
async function tab(port, url, width, height) {
  const target = await (await fetch('http://127.0.0.1:' + port + '/json/new?about:blank', {method:'PUT'})).json();
  const socket = new WebSocket(target.webSocketDebuggerUrl); sockets.push(socket);
  await new Promise((resolve, reject) => {socket.onopen = resolve; socket.onerror = reject;});
  let sequence = 0; const calls = new Map();
  socket.onmessage = event => {const m=JSON.parse(event.data);if(m.id){const c=calls.get(m.id);calls.delete(m.id);m.error?c.reject(new Error(JSON.stringify(m.error))):c.resolve(m.result);}};
  const rpc = (method, params={}) => new Promise((resolve,reject)=>{const id=++sequence;calls.set(id,{resolve,reject});socket.send(JSON.stringify({id,method,params}));});
  const evaluate = async expression => {
    const r=await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true});
    if(r.exceptionDetails)throw new Error(JSON.stringify(r.exceptionDetails));return r.result.value;
  };
  await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false});
  const cookie = await rpc('Network.setCookie', {url, name:'decklab_admin', value:fixture.ready.session,
    path:'/', httpOnly:true, sameSite:'Strict'});
  assert.ok(cookie.success, 'browser accepted the temporary session');
  const navigation = await rpc('Page.navigate', {url});
  assert.ok(!navigation.errorText, navigation.errorText);
  await wait(()=>evaluate('typeof Terminal === "function" && document.querySelectorAll(".dev").length===1'),'fixture UI ready');
  await evaluate(`
    window.fixtureTerminalHost = document.querySelector('#d-term');
    window.OriginalTerminal = Terminal;
    window.Terminal = class extends OriginalTerminal {
      constructor(...args) { super(...args); window.testTerm = this; }
    };
    document.querySelector('.dev').click()
  `);
  return {rpc,evaluate};
}
async function checkMount(browser, label, previous) {
  const result = await browser.evaluate(`(() => {
    const host = document.querySelector('#d-term');
    const mounts = host.querySelectorAll(':scope > .terminal-session-surface');
    const current = mounts[0], before = window.fixtureTerminalSurface;
    window.fixtureTerminalSurface = current;
    return {stableHost:host === fixtureTerminalHost && host.isConnected,
      mountCount:mounts.length, terminalCount:host.querySelectorAll('.xterm').length,
      ownsTerminal:!!current && current === window.testTerm?.element?.parentElement,
      reused:!!before && before === current, oldDetached:!!before && !before.isConnected};
  })()`);
  assert.equal(result.stableHost, true, label+' preserves the public terminal host');
  assert.equal(result.mountCount, 1, label+' has exactly one session surface');
  assert.equal(result.terminalCount, 1, label+' has exactly one xterm');
  assert.equal(result.ownsTerminal, true, label+' attaches the current xterm to the session surface');
  if (previous === 'replaced') assert.equal(result.oldDetached, true, label+' detaches the previous session surface');
  if (previous === 'retained') assert.equal(result.reused, true, label+' retains the current session surface');
}
function selectTerminalTab(browser, channel, role) {
  return wait(() => browser.evaluate(`(() => {
    const tab = [...document.querySelectorAll('#d-tabs button')]
      .find(button => button.dataset.kind === ${JSON.stringify(channel)});
    if (!tab) return false;
    tab.click();
    return true;
  })()`), role+' sees the '+channel+' tab');
}
function input(t, text) { return t.evaluate('testTerm.input(' + JSON.stringify(text) + ')'); }
function boardInput(channel) {
  const filename = path.join(path.dirname(geometryFile), 'input-' + channel + '.bin');
  return fs.existsSync(filename) ? fs.readFileSync(filename) : Buffer.alloc(0);
}

async function checkSerialResize(tab) {
  // Use the shell PTY itself as the oracle. A CSS-only fit leaves stty unchanged.
  await tab.rpc('Page.bringToFront');
  const prompt = 'testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().trim()==="root@fixture:~#"';
  await wait(() => tab.evaluate(prompt), 'idle shell before viewport change');
  const grid = 'testTerm.rows+" "+testTerm.cols';
  const before = await tab.evaluate(grid);
  const start = boardInput('serial').length;
  for (const width of [1400, 1320, 1240]) {
    await tab.rpc('Emulation.setDeviceMetricsOverride', {width, height:800, deviceScaleFactor:1, mobile:false});
  }
  await wait(async () => await tab.evaluate(grid) !== before && await tab.evaluate(prompt), 'serial shell follows window size');
  const current = await tab.evaluate(grid);
  const writes = boardInput('serial').subarray(start).toString();
  assert.equal(writes.match(/stty echoctl/g)?.length, 1, 'one size command for the resize burst');
  assert.ok(!writes.includes('infocmp'), 'shell environment is initialized only once');
  const file = path.join(path.dirname(geometryFile), 'serial-geometry.txt');
  await input(tab, 'stty size >serial-geometry.txt\r');
  await wait(() => fs.existsSync(file) && fs.readFileSync(file, 'utf8').trim() === current, 'serial PTY reports displayed rows and columns');
  await wait(() => tab.evaluate(prompt), 'idle shell after size check');
  await tab.rpc('Emulation.setDeviceMetricsOverride', {width:1500, height:900, deviceScaleFactor:1, mobile:false});
  await wait(async () => await tab.evaluate(grid) === before && await tab.evaluate(prompt), 'serial grid returns to original size');
  console.log('Serial PTY resize', before, '->', current, '->', before);
}
function withoutFocus(bytes) {
  // Bringing another tab forward may itself produce xterm focus reports.
  return Buffer.from(bytes.toString('latin1').replace(/\x1b\[[IO]/g, ''), 'latin1');
}
async function compose(tab, channel, role, committed) {
  await tab.rpc('Page.bringToFront');
  await tab.evaluate(`(() => {
    const textarea = testTerm.textarea;
    window.fixtureImeEvents = [];
    for (const type of ['compositionstart', 'compositionupdate', 'compositionend']) {
      textarea.addEventListener(type, event => fixtureImeEvents.push([event.type, event.data, event.isTrusted]));
    }
    fixtureTerminalHost.click();
    if (document.activeElement !== textarea) throw new Error('public terminal host click must focus the current xterm');
  })()`);
  const before = boardInput(channel).length;
  const preedit = 'decklabime';
  await tab.rpc('Input.imeSetComposition', {text:preedit, selectionStart:preedit.length, selectionEnd:preedit.length});
  await wait(()=>tab.evaluate(`fixtureImeEvents.some(([type, data, trusted]) =>
    type === 'compositionupdate' && data === ${JSON.stringify(preedit)} && trusted)`), channel+' '+role+' trusted IME preedit');
  const measuredInput = () => withoutFocus(boardInput(channel).subarray(before));
  // Give a mistaken early send enough time to traverse the existing HTTP queue.
  await delay(100);
  assert.equal(measuredInput().length, 0, channel+' '+role+' preedit must stay in Chromium');
  await tab.rpc('Input.imeSetComposition', {text:committed, selectionStart:committed.length, selectionEnd:committed.length});
  await wait(()=>tab.evaluate(`fixtureImeEvents.some(([type, data, trusted]) =>
    type === 'compositionupdate' && data === ${JSON.stringify(committed)} && trusted)`), channel+' '+role+' trusted CJK candidate');
  await delay(80);
  assert.equal(measuredInput().length, 0, channel+' '+role+' CJK candidate must stay in Chromium');
  await tab.rpc('Input.insertText', {text:committed});
  try {
    // Chromium can mark compositionend from Input.insertText as untrusted.
    // The trusted updates above and the received PTY bytes verify the path.
    await wait(()=>tab.evaluate(`fixtureImeEvents.some(([type, data]) =>
      type === 'compositionend' && data === ${JSON.stringify(committed)})`), channel+' '+role+' IME commit event');
  } catch (error) {
    console.error(channel, role, await tab.evaluate('fixtureImeEvents'));
    throw error;
  }
  const expected = role === 'owner' ? Buffer.from(committed, 'utf8') : Buffer.alloc(0);
  if (expected.length) {
    await wait(()=>measuredInput().length >= expected.length, channel+' owner commit reaches the PTY');
  }
  await delay(150);
  const received = measuredInput();
  assert.deepEqual(received, expected, channel+' '+role+' exact committed bytes');
  imeChecks.push({channel, role, preeditBytes:0, committed, boardBytesHex:received.toString('hex'),
    chromiumEvents:await tab.evaluate('fixtureImeEvents')});
}
async function checkIme(owner, observer, channel) {
  const before = boardInput(channel).length;
  await input(owner, 'i');
  await wait(()=>boardInput(channel).subarray(before).includes(Buffer.from('i')), channel+' enters Vim insert mode');
  await compose(owner, channel, 'owner', '汉字输入');
  await wait(()=>observer.evaluate(screen+'.lines.some(line=>line.includes("汉字输入"))'), channel+' observer sees the composition result');
  await compose(observer, channel, 'observer', '旁观禁止写入');
  await owner.rpc('Page.bringToFront');
  await input(owner, '\x1b');
}
async function runImeFixture(port, url) {
  const owner=await tab(port,url,1500,900), observer=await tab(port,url,950,620);
  const idlePrompt = 'testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().trim()==="root@fixture:~#"';
  await checkMount(owner, 'IME controller initial serial');
  await checkMount(observer, 'IME observer initial serial');
  for (const channel of ['ssh', 'serial']) {
    await selectTerminalTab(owner, channel, 'IME controller');
    await selectTerminalTab(observer, channel, 'IME observer');
    await checkMount(owner, channel+' IME controller', 'replaced');
    await checkMount(observer, channel+' IME observer', 'replaced');
    await wait(()=>owner.evaluate(idlePrompt), channel+' IME fixture shell is idle');
    if (channel === 'serial') await owner.evaluate('document.querySelector("#b-input-owner").click()');
    else await owner.evaluate('if (document.querySelector("#d-in").disabled) document.querySelector("#b-takeover").click()');
    await wait(()=>owner.evaluate('!document.querySelector("#d-in").disabled'), channel+' IME fixture owner can write');
    await wait(()=>observer.evaluate('document.querySelector("#d-in").disabled'), channel+' IME fixture observer is read-only');
    await input(owner, 'vim -Nu NONE -n sample.txt\r');
    await wait(()=>owner.evaluate('testTerm.buffer.active.type==="alternate"'), channel+' owner Vim for IME');
    await wait(()=>observer.evaluate('testTerm.buffer.active.type==="alternate"'), channel+' observer Vim for IME');
    await checkIme(owner, observer, channel);
    await input(owner, '\x1b:q!\r');
    await wait(()=>owner.evaluate(idlePrompt), channel+' returns to a shell after IME');
    if (channel === 'serial') await owner.evaluate('document.querySelector("#b-input-owner").click()');
  }
  assert.deepEqual(workerIdentity(), worker, 'the same native parser served both sessions');
  const output = process.env.DECKLAB_TEST_TERMINAL_RECEIPT;
  if (output) {
    const digest = createHash('sha256');
    for await (const chunk of fs.createReadStream('/proc/'+worker.pid+'/exe')) digest.update(chunk);
    worker.sha256 = digest.digest('hex');
    fs.writeFileSync(output, JSON.stringify({simulated:true, hardwareAccess:false, worker, imeChecks}, null, 2)+'\n', {mode:0o600});
  }
  console.log('Chromium IME smoke passed: stable terminal host, one surface per session, terminal focus, exact committed CJK bytes on serial and SSH PTYs, no bytes from read-only observers.');
}
const pasteSample = '#!/bin/sh\r\nif true; then\r\n\t  printf "PASTE汉字"\n\n\tprintf "second line"\r\nfi';
async function checkVimPaste(t, name, method) {
  const file = path.join(path.dirname(geometryFile), name);
  await input(t, '\x1b:%delete _\r:set autoindent expandtab shiftwidth=4 tabstop=4\ri');
  await wait(()=>t.evaluate('testTerm.modes.bracketedPasteMode'),'Vim enabled bracketed paste');
  const dimensions = await t.evaluate(`(async () => {
    const clipboard = new DataTransfer();
    clipboard.setData('text/plain', ${JSON.stringify(pasteSample)});
    const host = document.querySelector('#d-term');
    const measure = () => [testTerm.cols,testTerm.rows,testTerm.options.fontSize,host.clientHeight].join(':');
    const before = measure(), method = ${JSON.stringify(method)};
    document.querySelector('#d-kbd').checked = false;
    if (method === 'right-click') {
      navigator.clipboard.readText = () => Promise.resolve(clipboard.getData('text/plain'));
      host.querySelector('.xterm-screen').dispatchEvent(new MouseEvent('contextmenu',
        {button:2,bubbles:true,cancelable:true}));
      await new Promise(resolve=>setTimeout(resolve,150));
      delete navigator.clipboard.readText;
    } else {
      if (method === true) {
        navigator.clipboard.readText = () => Promise.reject(new Error('permission denied by fixture'));
        document.querySelector('#b-paste').click();
        await new Promise(resolve=>setTimeout(resolve,0));
        delete navigator.clipboard.readText;
      }
      const target = method === true ? document.querySelector('.terminal-paste-field') : testTerm.textarea;
      target.dispatchEvent(new ClipboardEvent('paste', {clipboardData:clipboard,bubbles:true,cancelable:true}));
    }
    document.querySelector('#d-kbd').checked = true;
    return [before,measure()];
  })()`);
  assert.equal(dimensions[0],dimensions[1],name+' keeps viewport and terminal grid stable');
  await input(t, '\x1b:w! ' + name + '\r');
  // Vim creates the file before writing its bytes.
  await wait(()=>fs.existsSync(file) && fs.statSync(file).size > 0,'Vim saved ' + name);
  assert.equal(fs.readFileSync(file,'utf8'),pasteSample.replace(/\r\n/g,'\n')+'\n',name+' bytes');
}
const screen = `(() => {const b=testTerm.buffer.active;return {cols:testTerm.cols,rows:testTerm.rows,x:b.cursorX,y:b.cursorY,type:b.type,lines:Array.from({length:testTerm.rows},(_,i)=>b.getLine(b.baseY+i)?.translateToString()||'')};})()`;
// Inspect only children of this fixture. The selected executable must
// correspond to the process that actually parsed both terminal streams.
function workerIdentity() {
  const tasks = '/proc/' + fixture.child.pid + '/task';
  const children = new Set();
  for (const tid of fs.readdirSync(tasks)) {
    try {
      for (const pid of fs.readFileSync(path.join(tasks, tid, 'children'), 'utf8').trim().split(/\s+/)) {
        if (pid) children.add(Number(pid));
      }
    } catch (error) { if (error.code !== 'ENOENT') throw error; }
  }
  const configured = process.env.DECKLAB_TERMINAL_GO_WORKER;
  const expected = fs.realpathSync(configured || process.env.DECKLAB_TEST_TERMINAL_WORKER);
  const matches = [...children].filter(pid => fs.readlinkSync('/proc/' + pid + '/exe') === expected);
  assert.equal(matches.length, 1, 'expected one live native terminal worker');
  return {pid:matches[0], executable:expected, mode:configured ? 'configured' : 'candidate'};
}

(async () => {
  assert.equal(process.platform, 'linux', 'the shared PTY fixture requires Linux');
  const workers = ['DECKLAB_TEST_TERMINAL_WORKER', 'DECKLAB_TERMINAL_GO_WORKER'].filter(key => process.env[key]);
  assert.equal(workers.length, 1, 'set DECKLAB_TERMINAL_GO_WORKER or DECKLAB_TEST_TERMINAL_WORKER to one native worker');
  fixture = await startStationFixture('stationcore', 'TestSharedTerminalBrowser', {
    DECKLAB_SHARED_TERMINAL_BROWSER:'1', DECKLAB_SHARED_TERMINAL_ROOT:root,
    [workers[0]]:fs.realpathSync(process.env[workers[0]])
  });
  const {url, geometry_file} = fixture.ready;
  geometryFile = geometry_file;
  worker = workerIdentity();
  const launched=await launchBrowser(profile);chrome=launched.chrome;
  if (process.argv[2] === '--ime') {
    await runImeFixture(launched.port, url);
    return;
  }
  const a=await tab(launched.port,url,1500,900);
  await checkMount(a, 'controller initial serial');
  const fitsWithNotice=await a.evaluate(`(() => {
    const host=document.querySelector('#d-term'), notice=document.querySelector('#d-size-status');
    const before=host.getBoundingClientRect().height;
    notice.textContent='正在同步串口终端尺寸…';
    const during=host.getBoundingClientRect().height;
    notice.textContent='';
    return before > 0 && before === during && during === host.getBoundingClientRect().height;
  })()`);
  assert.ok(fitsWithNotice,'serial size notice leaves the terminal viewport unchanged');
  await selectTerminalTab(a, 'ssh', 'controller');
  await checkMount(a, 'controller serial to SSH switch', 'replaced');
  await wait(()=>a.evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().includes("root@fixture")'),'SSH root prompt');
  // This SSH session was created by the fixture before either browser joined.
  await a.evaluate('if (document.querySelector("#d-in").disabled) document.querySelector("#b-takeover").click()');
  await wait(()=>a.evaluate('!document.querySelector("#d-in").disabled'),'first browser controls the shared SSH session');
  await delay(500);
  await input(a, 'vim -Nu NONE -n -c \'autocmd VimResized * call writefile([&columns."x".&lines],"vim-geometry.txt")\' sample.txt\r');
  await wait(()=>a.evaluate('testTerm.buffer.active.type==="alternate"'),'SSH Vim alternate screen');
  const b=await tab(launched.port,url,950,620);
  await checkMount(b, 'observer initial serial');
  await selectTerminalTab(b, 'ssh', 'observer');
  await checkMount(b, 'observer serial to SSH switch', 'replaced');
  await wait(()=>b.evaluate('testTerm.buffer.active.type==="alternate"'),'observer joins running Vim');
  await delay(200);
  assert.deepEqual(await b.evaluate(screen),await a.evaluate(screen),'late observer sees the canonical Vim screen');
  assert.equal(await b.evaluate('document.querySelector("#d-in").disabled'),true,'observer cannot resize or write');
  await delay(300);
  await input(a, 'iSHARED-EDIT\x1b');
  await wait(()=>b.evaluate('Array.from({length:testTerm.rows},(_,i)=>testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+i)?.translateToString()||"").some(s=>s.includes("SHARED-EDIT"))'),'live shared edit');
  await checkVimPaste(a, 'ssh-paste.txt', false);
  await wait(()=>b.evaluate('Array.from({length:testTerm.rows},(_,i)=>testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+i)?.translateToString()||"").some(s=>s.includes("PASTE汉字"))'),'UTF-8 multiline paste');
  await input(a, '\x1b');
  let consecutiveMatches = 0;
  await wait(async () => {
    const [controller, observer] = await Promise.all([a.evaluate(screen), b.evaluate(screen)]);
    consecutiveMatches = JSON.stringify(controller) === JSON.stringify(observer) ? consecutiveMatches + 1 : 0;
    return consecutiveMatches >= 2;
  }, 'live screens converge with identical cursor and modes after escape');
  const beforeRejoin = await a.evaluate(screen);
  const sshInputBeforeRejoin = boardInput('ssh').length;
  await selectTerminalTab(b, 'serial', 'observer');
  await checkMount(b, 'observer SSH to serial switch', 'replaced');
  await selectTerminalTab(b, 'ssh', 'observer rejoining Vim');
  await checkMount(b, 'observer returns to SSH', 'replaced');
  await wait(async()=>JSON.stringify(await b.evaluate(screen))===JSON.stringify(beforeRejoin),
    'rejoining Vim restores identical alternate screen, grid and cursor');
  assert.equal(await b.evaluate('document.querySelector("#d-in").disabled'), true, 'rejoining remains read-only');
  assert.deepEqual(await a.evaluate(screen), beforeRejoin, 'observer remount leaves the controller screen intact');
  assert.equal(withoutFocus(boardInput('ssh').subarray(sshInputBeforeRejoin)).length, 0,
    'observer remount sends no input to the SSH PTY');
  async function chooseFont(value) {
    await b.evaluate(`(() => {const picker=document.querySelector('#terminal-font-size');
      picker.value=${JSON.stringify(value)}; picker.dispatchEvent(new Event('change'));})()`);
  }
  await chooseFont('24');
  await wait(()=>b.evaluate(`(() => {const host=document.querySelector('#d-term');
    host.scrollLeft=40; host.scrollTop=30;
    return testTerm.options.fontSize===24 && host.scrollLeft>0 && host.scrollTop>0;
  })()`),'observer can zoom and pan the fixed Vim grid');
  assert.deepEqual(await b.evaluate(screen),await a.evaluate(screen),'local zoom preserves the shared grid');
  await chooseFont('auto');
  await wait(()=>b.evaluate('!document.querySelector("#d-term").classList.contains("terminal-fixed-zoom")'),'automatic fitting restored');
  await b.evaluate('new Promise(resolve=>testTerm.write(new Uint8Array([27,80,43,113,65]),resolve))');
  await b.evaluate('document.querySelector("#b-redraw").click()');
  await wait(()=>b.evaluate('testTerm.buffer.active.type==="alternate"'),'observer redraw restores Vim');
  await wait(async()=>JSON.stringify(await a.evaluate(screen))===JSON.stringify(await b.evaluate(screen)), 'snapshot screen converges');
  assert.deepEqual(await b.evaluate(screen),await a.evaluate(screen),'redraw restores the same alternate screen without writing to the source');
  const previousCols=await b.evaluate('testTerm.cols');
  await wait(()=>b.evaluate('!document.querySelector("#b-takeover").disabled'),'observer can request control after redraw');
  await b.evaluate('document.querySelector("#b-takeover").click()');
  await wait(()=>a.evaluate('document.querySelector("#d-in").disabled'),'old controller becomes read-only');
  await wait(()=>b.evaluate('!document.querySelector("#d-in").disabled'),'new controller input');
  await checkMount(b, 'control handover', 'retained');
  await wait(()=>b.evaluate('testTerm.cols<'+previousCols),'new controller drives the real PTY width');
  try {
    await wait(async()=>fs.existsSync(geometryFile)&&fs.readFileSync(geometryFile,'utf8').trim()===await b.evaluate('testTerm.cols+"x"+testTerm.rows'),'Vim receives the actual SSH PTY resize event');
  } catch (error) {
    console.log('Vim size marker',fs.existsSync(geometryFile)?fs.readFileSync(geometryFile,'utf8'):'missing');
    console.log('Source screen',await b.evaluate(screen)); throw error;
  }
  await delay(500);
  assert.deepEqual(await b.evaluate(screen),await a.evaluate(screen),'PTY resize redraw reaches both viewers');
  await input(b, '\x1b:q!\r');
  await wait(()=>a.evaluate('testTerm.buffer.active.type==="normal"'),'Vim exit restores the normal screen');
  await a.evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(b=>b.dataset.kind==="serial").click()');
  await wait(()=>a.evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().includes("root@fixture")'),'serial root prompt');
  await input(a, 'printf "SERIAL-ROUNDTRIP\\n"\r');
  await wait(()=>a.evaluate('Array.from({length:testTerm.rows},(_,i)=>testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+i)?.translateToString()||"").some(line=>line.includes("SERIAL-ROUNDTRIP"))'),'serial roundtrip marker');
  await checkSerialResize(a);
  await a.evaluate('document.querySelector("#b-records").click()');
  await wait(()=>a.evaluate('!!document.querySelector("#d-logs .log-row button")'),'serial archive');
  await wait(()=>a.evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().trim()==="root@fixture:~#"'),'serial setup finishes after opening sidebar');
  await delay(700);
  const serialBefore=await a.evaluate(screen);
  assert.ok(serialBefore.lines.some(line=>line.includes('SERIAL-ROUNDTRIP')));
  assert.equal(await a.evaluate('document.querySelector("#d-status").textContent'), '',
    'completed serial setup must clear its notice in the real browser');
  // Return to a quiet UART without sending Enter or triggering more output.
  // Exercise both kinds of inactive tabs; no source resize should be needed.
  for(const destination of ['log','ssh','log']) {
    if(destination==='log') await a.evaluate('document.querySelector("#d-logs .log-row button").click()');
    else await a.evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(b=>b.dataset.kind==="ssh").click()');
    await delay(200);
    await a.evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(b=>b.dataset.kind==="serial").click()');
    await wait(()=>a.evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().trim()==="root@fixture:~#"'),'quiet serial snapshot after '+destination);
    await delay(200);
    assert.deepEqual(await a.evaluate(screen),serialBefore,'switching from '+destination+' restores the complete quiet UART');
    assert.ok(await a.evaluate('testTerm.options.fontSize>=10'),'sidebar fitting must not collapse text into a thin strip');
  }
  await a.evaluate('document.querySelector("#b-records-close").click()');
  await input(a, 'vim -Nu NONE -n sample.txt\r');
  await wait(()=>a.evaluate('testTerm.buffer.active.type==="alternate"'),'serial Vim');
  await b.evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(b=>b.dataset.kind==="serial").click()');
  await wait(()=>b.evaluate('testTerm.buffer.active.type==="alternate"'),'serial observer snapshot');
  await delay(200);
  assert.deepEqual(await b.evaluate(screen),await a.evaluate(screen),'serial Vim has the same grid and screen for both viewers');
  await checkVimPaste(a, 'serial-paste.txt', true);
  await checkVimPaste(a, 'serial-right-paste.txt', 'right-click');
  await input(a, '\x1b:q!\r');
  await wait(()=>a.evaluate('testTerm.buffer.active.type==="normal"'),'serial Vim exit');
  const idlePrompt = 'testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().trim()==="root@fixture:~#"';
  await wait(()=>a.evaluate(idlePrompt),'idle shell after Vim');
  await delay(800);
  const geometryAfterReturn = `new Promise(resolve => {
    const term = testTerm, host = document.querySelector('#d-term'), geometry = new Set();
    const measure = () => geometry.add([term.cols,term.rows,term.options.fontSize,host.clientWidth,host.clientHeight].join(':'));
    measure();
    const timer = setInterval(measure, 20);
    term.input('\\r');
    setTimeout(() => { clearInterval(timer); measure(); resolve([...geometry]); }, 900);
  })`;
  const responsiveGeometry = await a.evaluate(geometryAfterReturn);
  assert.deepEqual(responsiveGeometry,[responsiveGeometry[0]],'Return with a responsive shell keeps the grid and font stable');
  await input(a, "stty -echo; printf '\\nQUIET-PTY\\n'; sleep 3; stty echo\r");
  await wait(()=>a.evaluate('Array.from({length:testTerm.rows},(_,i)=>testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+i)?.translateToString().trim()).includes("QUIET-PTY")'),'silent console fixture');
  const silentGeometry = await a.evaluate(geometryAfterReturn);
  assert.deepEqual(silentGeometry,[silentGeometry[0]],'Return with no output keeps the grid and font stable');

  console.log('Shared terminal smoke passed: stable host and keyed session surfaces, real Vim over serial/SSH PTYs, exact native, toolbar and right-click paste bytes, stable paste geometry, read-only rejoin, live edits, takeover, resize and quiet tab restoration.');
})().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{
  for(const socket of sockets)socket.close();
  try {
    await stopBrowser(chrome);
  } finally {
    try { if (fixture) await fixture.close(); }
    finally { await fs.promises.rm(profile,{recursive:true,force:true,maxRetries:10,retryDelay:100}); }
  }
});
