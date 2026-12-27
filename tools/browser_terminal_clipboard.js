'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function terminalClipboard({evaluate,rpc,out,posts,writes}) {
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  async function until(check, label) {
    for (let i=0; i<100; i++) {
      if (await check()) return;
      await wait(45);
    }
    throw new Error(label+': '+await evaluate("JSON.stringify([document.activeElement.outerHTML.slice(0,180),document.querySelector('#d-clipboard-status').textContent])")
      +' / '+JSON.stringify(writes));
  }
  const visible = (expression,label) => until(()=>evaluate(expression),label);
  const click = id => evaluate('document.getElementById('+JSON.stringify(id)+').click()',true);
  const board = key => evaluate('document.querySelector(\'#grid [data-key="'+key+'"]\').click()');
  async function key(type,key,code,keyCode,modifiers=0) {
    await rpc('Input.dispatchKeyEvent',{type,key,code,windowsVirtualKeyCode:keyCode,modifiers});
  }
  async function nativePaste() {
    await key('keyDown','Control','ControlLeft',17,2);
    await key('keyDown','v','KeyV',86,2);
    await key('keyUp','v','KeyV',86,2);
    await key('keyUp','Control','ControlLeft',17);
  }
  const origin = await evaluate('location.origin');
  assert.equal(await evaluate('window.isSecureContext && !!navigator.clipboard?.readText'),true);
  await rpc('Page.bringToFront');
  await rpc('Browser.grantPermissions',{origin,permissions:['clipboardReadWrite','clipboardSanitizedWrite']});
  await evaluate(`window.nativeClip = navigator.clipboard;
    window.pasteEvents = [];
    window.addEventListener('paste', event => pasteEvents.push({trusted:event.isTrusted,tag:event.target.tagName}),true);
    window.fixtureTerms = []; const Original = window.Terminal;
    window.Terminal = class extends Original {constructor(...args) {super(...args);fixtureTerms.push(this);}};
  `);
  const setClipboard = text => evaluate('nativeClip.writeText('+JSON.stringify(text)+')',true);
  const terminalReady = () => visible('fixtureTerms.at(-1)?.modes.bracketedPasteMode','terminal bracketed paste enabled');
  const field = 'document.querySelector(".terminal-paste-field")';
  const xtermFocus = () => evaluate('fixtureTerms.at(-1).focus()');
  let expected = 0;
  async function sent(text,key='milkv2') {
    await until(()=>writes.length>expected,'ordered input received');
    assert.equal(writes.length,expected+1);
    const {data,sid,key:target} = writes[expected++];
    assert.deepEqual([target,sid,data],[key,'serial','\x1b[200~'+text+'\x1b[201~']);
  }
  async function shot(filename) {
    const {data} = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,filename+'.png'),Buffer.from(data,'base64'));
  }
  await board('milkv2'); await terminalReady();
  await setClipboard('toolbar fixture');
  await click('b-paste'); await sent('toolbar fixture');
  await setClipboard('native terminal fixture');
  await xtermFocus(); await nativePaste(); await sent('native terminal fixture');
  assert.ok(await evaluate('pasteEvents.at(-1)?.trusted'));

  // Confirming an IME candidate with Enter must not send the draft or Return.
  await xtermFocus();
  await rpc('Input.imeSetComposition',{text:'wen',selectionStart:3,selectionEnd:3});
  await key('keyDown','Enter','Enter',13); await key('keyUp','Enter','Enter',13);
  await rpc('Input.insertText',{text:'文'});
  await until(()=>writes.length>expected,'IME text received');
  assert.deepEqual(writes.slice(expected).map(r=>[r.key,r.sid,r.data]),[['milkv2','serial','文']]);
  expected++;

  // Search highlights use xterm selections too. A delayed copy must not
  // take focus from the search field and route the next paste to the board.
  await setClipboard('search draft');
  await evaluate('document.getElementById("terminal-search").focus()');
  await rpc('Input.insertText',{text:'clipboard-fixture'});
  await key('keyDown','Enter','Enter',13); await key('keyUp','Enter','Enter',13);
  await visible('fixtureTerms.at(-1).getSelection() === "clipboard-fixture"','search match highlighted');
  await wait(300); // Cross the selection-to-clipboard debounce.
  assert.equal(await evaluate('document.activeElement.id'),'terminal-search');
  assert.equal(await evaluate('nativeClip.readText()'),'search draft');
  await nativePaste();
  assert.ok(await evaluate('document.activeElement.value.includes("search draft")'));
  assert.equal(writes.length,expected);
  await key('keyDown','Escape','Escape',27); await key('keyUp','Escape','Escape',27);
  await xtermFocus();
  await evaluate('fixtureTerms.at(-1).select(0,0,9)');
  await visible('nativeClip.readText().then(text=>text==="clipboard")','focused selection still copies');
  assert.ok(await evaluate('document.activeElement === fixtureTerms.at(-1).textarea'));
  await evaluate('fixtureTerms.at(-1).select(0,0,7); document.getElementById("d-in").focus()');
  await wait(300);
  assert.equal(await evaluate('document.activeElement.id'),'d-in');
  assert.equal(await evaluate('nativeClip.readText()'),'clipboard');
  await xtermFocus();

  await setClipboard('fallback fixture');
  await rpc('Browser.setPermission',{origin,permission:{name:'clipboard-read'},setting:'denied'});
  await visible('navigator.permissions.query({name:"clipboard-read"}).then(p=>p.state==="denied")','real Clipboard API permission denial');
  await click('b-paste'); await visible('document.activeElement === '+field,'focused fallback after denial');
  await shot('fallback');
  await nativePaste(); await sent('fallback fixture');
  assert.ok(await evaluate('!'+field+' && pasteEvents.at(-1)?.trusted'));
  await evaluate("Object.defineProperty(navigator,'clipboard',{configurable:true,value:undefined})");
  await click('b-paste'); await visible('document.activeElement === '+field,'fallback without Clipboard API');
  await key('keyDown','Escape','Escape',27); await key('keyUp','Escape','Escape',27);
  assert.ok(await evaluate('!'+field+' && document.activeElement===fixtureTerms.at(-1).textarea'));
  await evaluate('delete navigator.clipboard');
  await rpc('Browser.grantPermissions',{origin,permissions:['clipboardReadWrite','clipboardSanitizedWrite']});
  await setClipboard('right button fixture');
  await xtermFocus();
  const point=await evaluate(`(() => {const r=document.getElementById('d-term').getBoundingClientRect();
    return {x:r.x+r.width/2,y:r.y+r.height/2};})()`);
  await rpc('Input.dispatchMouseEvent',{type:'mousePressed',...point,button:'right',buttons:2,clickCount:1});
  await rpc('Input.dispatchMouseEvent',{type:'mouseReleased',...point,button:'right',buttons:0,clickCount:1});
  await sent('right button fixture');
  await shot('right-click');

  await evaluate(`window.fixtureEditable=document.createElement('div');
    fixtureEditable.contentEditable='true'; document.body.appendChild(fixtureEditable);fixtureEditable.focus();`);
  await setClipboard('editable fixture');
  await nativePaste();
  await visible('fixtureEditable.textContent === "editable fixture"','native contenteditable paste');
  await evaluate('fixtureEditable.remove()');
  // A button outside an editable field in an open product dialog should also
  // keep its paste event. Inspect whether the trusted event reached the dialog.
  await click('b-file-transfer');
  await visible('document.getElementById("file-transfer-dialog").open','real file-transfer dialog opened');
  await evaluate(`const dialog = document.getElementById('file-transfer-dialog');
    window.dialogPastes=[]; dialog.addEventListener('paste',e=>dialogPastes.push({trusted:e.isTrusted,prevented:e.defaultPrevented}));
    document.getElementById('ft-close').focus();`);
  await nativePaste();
  await visible('dialogPastes.some(p=>p.trusted && !p.prevented)','dialog paste bubbles without being routed to terminal');
  await click('ft-close');
  assert.equal(writes.length,expected);

  await evaluate(`Object.defineProperty(navigator,'clipboard',{configurable:true,value:{readText:()=>new Promise(done=>{window.releaseRead=done;})}})`);
  await click('b-paste'); await visible('typeof window.releaseRead==="function"','hold async read');
  await board('musepi2'); await terminalReady();
  await evaluate("releaseRead('stale fixture');delete navigator.clipboard");
  // A fresh, ordered input in the new session provides a fence after the late read.
  await setClipboard('second board fixture'); await click('b-paste'); await sent('second board fixture','musepi2');
  assert.equal(writes.some(row=>row.data.includes('stale fixture')),false);
  assert.equal(posts.filter(route=>route==='/api/session-send').length,expected);
  const receipts={browser:(await rpc('Browser.getVersion')).product,trustedPastes:await evaluate('pasteEvents'),writes,
    scope:'Dedicated headless Ozone clipboard, loopback mocked devices'};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipts,null,2)+'\n');
  console.log('Terminal clipboard verified API access, fallback, native paste, right-click, editor/dialog routing and stale results.');
};
