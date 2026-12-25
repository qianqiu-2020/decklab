'use strict';
// Only the loopback test server sees these queries. Both attachments reuse the
// same device key and lack a serial, as for an unidentified port after a swap.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const key = 'musepi2', file = 'serial-20260102.log';
const portKey = 'interface-0123456789abcdef', portCapture = '1234567890abcdef12345678';
const command = name => 'echo "fixture ' + name + ' <&>"';
function fixture() {
  let device, name = 'one';
  const queries = [], previews = [], hold = {frequent:false, history:false, catalogue:false}, pending = new Map();
  function replace(next) {
    name = next;
    Object.assign(device,{key,serial:'',label:'Fixture '+name,by_path:'fixture-port-'+name,
      connection_id:'fixture-attach-'+name,input_owner:null,state:'online',alive:true});
    if (name==='identified') Object.assign(device,{serial:'BOARD-1',archive_keys:[portKey],management_mode:'board'});
  }
  const row = (n,board) => ({command:command(board+' history '+n),kind:n%2?'adb':'serial',
    file,off:n*128,repeat_count:n===30?3:1,at:'2026-01-02 03:04:05'});
  function serve(req,u,json) {
    if(req.method!=='GET' || u.searchParams.get('key')!==key) return false;
    if(u.pathname==='/api/logs') {
      const selected=u.searchParams.get('archive_connection') || device.connection_id;
      const captures = name==='two' ? [device.connection_id,'fixture-previous-two'].map(id=>({
        id,current:id===device.connection_id,size:4096,started:'2026-01-02 03:04:05'})) : [];
      const result={key,serial:'',files:[{kind:'serial',name:file,size:4096}],boots:[],
        connections:captures,archive_connection:captures.length ? selected : ''};
      if(hold.catalogue && selected==='fixture-previous-two') {
        hold.catalogue=false;
        pending.set('catalogue',()=>json(result));
      } else json(result);
      return true;
    }
    if(u.pathname==='/api/log') {
      const query=Object.fromEntries(u.searchParams);previews.push(query);
      const off=Number(query.off)||0, capture=query.archive_connection==='fixture-previous-two' ? 'past-two'
        : query.archive_connection==='fixture-attach-one' ? 'one'
        : query.archive_key===portKey && query.archive_connection===portCapture ? 'port' : name;
      json({file,current:false,lines:[{file,off,text:command(capture+' history '+off/128)}],range:{start:off,size:4096}});
      return true;
    }
    if(u.pathname!=='/api/commands') return false;
    const query=Object.fromEntries(u.searchParams), view=query.view || 'quick',
      owner=query.archive_connection==='fixture-previous-two' ? 'past-two' : name;
    queries.push({...query,fixture_owner:owner});
    const offset=Number(query.offset)||0, count=owner==='one'?31:1;
    const result = view==='history'
      ? {total:count,commands:Array.from({length:Math.max(0,Math.min(30,count-offset))},(_,i)=>row(offset+i,owner))}
      : {commands:[{command:command(owner),use_count:2}]};
    if(hold[view] && owner==='one' && !pending.has(view)) {
      hold[view]=false;
      pending.set(view,()=>json({...result,fixture_marker:'released-'+view}));
    } else json(result);
    return true;
  }
  return {attach(d){device=d;replace('one');},serve,replace,queries,previews,hold,pending,
    release(view){const reply=pending.get(view);assert.ok(reply,view);pending.delete(view);reply();}};
}

async function run({evaluate,rpc,out,mock,posts}) {
  const q = selector => 'document.querySelector('+JSON.stringify(selector)+')';
  const grid='#grid > .dev[data-key="'+key+'"]', history='#d-command-history .command-history-item', chip='#d-commands .command-chip';
  const click = selector=>evaluate(q(selector)+'.click()');
  const text = selector=>evaluate(q(selector)+'?.textContent');
  const clearDraft = ()=>evaluate(`{const input=${q('#d-in')};input.value='';input.dispatchEvent(new Event('input',{bubbles:true}));}`);
  async function checkLineLink(connection, off, device=key) {
    await click('#archive-copy-line');
    const hash = await evaluate('new URL(window.copiedLine).hash');
    assert.deepEqual(Object.fromEntries(new URLSearchParams(hash.slice(1))), {device, log:file, at:String(off), connection});
    return hash;
  }
  const paint=()=>evaluate('new Promise(done=>requestAnimationFrame(()=>requestAnimationFrame(done)))');
  async function wait(fn,description) {
    for(let n=0;n<140;n++) {
      if(await fn()) return;
      await new Promise(resolve=>setTimeout(resolve,50));
    }
    throw new Error(description+' ('+[await text('#d-name'),await text('#d-status'),await text('#command-history-status')].join(' / ')+')');
  }
  const matches = (selector,expected)=>wait(async()=>await text(selector)===expected,selector+' should display '+expected);
  async function tool(name) {await click('#terminal-tools-trigger');await click('#'+name);}
  const frame=async name=>fs.writeFileSync(path.join(out,name+'.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await evaluate(`(() => {
    const original = window.fetch;
    window.historyReplies = [];
    Object.defineProperty(navigator.clipboard, 'writeText', {configurable:true,
      value:async url => { window.copiedLine = url; }});
    window.fetch = async (...args) => {
      const res = await original(...args);
      if(new URL(res.url).pathname !== '/api/commands') return res;
      const parse = res.json.bind(res);
      res.json = async () => {
        const body = await parse();
        if (body.fixture_marker) historyReplies.push(body.fixture_marker);
        return body;
      };
      return res;
    };
  })()`);
  await click(grid);
  await matches('#d-name','Fixture one');
  await tool('b-command-nav');
  await matches('#command-history-position','1–30 / 31');
  await click('#command-history-next');
  await matches('#command-history-position','31–31 / 31');
  await matches(history+' code',command('one history 30'));
  await matches(history+' .command-use-count','×3');
  assert.ok(await evaluate(q('#command-history-next')+'.disabled'));
  await frame('archived-page');
  await click(history);
  await matches('#archive-pages .archive-line[aria-current="true"]',command('one history 30'));
  assert.deepEqual([mock.previews[0].key,mock.previews[0].serial,mock.previews[0].file,mock.previews[0].off],
    [key,'',file,'3840']);
  const originalLink = await checkLineLink('fixture-attach-one',3840);
  await tool('b-commands');
  await matches(chip+' code',command('one'));
  await click(chip);
  assert.match(await text('#d-status'),/只读/);
  assert.equal(await evaluate(q('#d-in')+'.value'),'');
  await evaluate('window.oldCommandChip='+q(chip));
  mock.hold.frequent=true;
  await click('#d-tabs [data-kind="serial"]');
  await wait(()=>mock.pending.has('frequent'),'previous frequent result held during tab switch');
  await evaluate('oldCommandChip.click()');
  assert.deepEqual(await evaluate('['+q('#d-in')+'.value,document.activeElement==='+q('#d-in')+']'),[command('one'),true]);
  await frame('same-board-serial');
  await clearDraft();
  await tool('b-command-nav');
  await matches(history+' code',command('one history 0'));
  await evaluate('window.oldHistoryRow='+q(history));
  mock.hold.history=true;
  await click('#command-history-next');
  await wait(()=>mock.pending.has('history'),'previous archive page held');
  assert.equal(await evaluate('oldHistoryRow.isConnected'),false);
  mock.replace('two');
  await wait(()=>evaluate(q(grid)+'.textContent.includes("Fixture two")'),'device polling observed a different USB attachment');
  await evaluate('oldCommandChip.click();oldHistoryRow.click()');
  assert.equal(await evaluate(q('#d-in')+'.value'),'','detached physical board cannot prefill the active terminal');
  mock.release('history');
  await wait(()=>evaluate('historyReplies.includes("released-history")'),'the delayed archive response was received');
  await paint();
  assert.equal(await text(history+' code'),undefined,'a stale page cannot appear on a replaced physical attachment');
  await click(grid);
  await matches('#d-name','Fixture two');
  await matches(history+' code',command('two history 0'));
  await tool('b-commands');
  await matches(chip+' code',command('two'));
  assert.equal(await evaluate('oldCommandChip.isConnected'),false);
  await evaluate('oldCommandChip.click();oldHistoryRow.click()');
  assert.equal(await evaluate(q('#d-in')+'.value'),'');
  mock.release('frequent');
  await wait(()=>evaluate('historyReplies.includes("released-frequent")'),'the delayed frequent response was received');
  await paint();
  await matches(chip+' code',command('two'));
  assert.equal(mock.previews.length,1,'stale row must not reopen a log');
  await click(chip);
  assert.equal(await evaluate(q('#d-in')+'.value'),command('two'));
  await frame('replacement-board');
  // Selecting another historical capture changes command scope immediately.
  // Keep the catalog response pending while checking both the old chip and a new request.
  await evaluate('window.previousCaptureChip='+q(chip));
  await clearDraft();
  await click('#b-records');
  await click('#record-tab-logs');
  await wait(()=>evaluate(q('#archive-connections select')+'?.options.length===2'),'second capture available');
  mock.hold.catalogue=true;
  await evaluate(`{const s=${q('#archive-connections select')};s.value='fixture-previous-two';s.dispatchEvent(new Event('change',{bubbles:true}));}`);
  await wait(()=>mock.pending.has('catalogue'),'new catalog request remains pending');
  await evaluate('previousCaptureChip.click()');
  assert.equal(await evaluate(q('#d-in')+'.value'),'','old capture cannot prefill while the catalog reloads');
  await tool('b-command-nav');
  await matches(history+' code',command('past-two history 0'));
  assert.equal(mock.queries.filter(query=>query.view==='history').at(-1).archive_connection,'fixture-previous-two');
  mock.release('catalogue');
  await click(history);
  await matches('#archive-pages .archive-line[aria-current="true"]',command('past-two history 0'));
  const archived=mock.previews.at(-1);
  assert.deepEqual([archived.key,archived.serial,archived.file,archived.off,archived.archive_connection],
    [key,'',file,'0','fixture-previous-two']);
  await checkLineLink('fixture-previous-two',0);
  assert.equal(mock.previews.length,2);
  await frame('selected-capture-archive');
  await evaluate('location.hash='+JSON.stringify(originalLink));
  await matches('#archive-pages .archive-line[aria-current="true"]',command('one history 30'));
  assert.equal(mock.previews.at(-1).archive_connection,'fixture-attach-one');
  await checkLineLink('fixture-attach-one',3840);
  assert.ok(mock.queries.filter(query=>query.key===key).every(query=>query.serial===''));
  const lateResponses = await evaluate('historyReplies');
  mock.replace('identified');
  const hash = '#device='+portKey+'&log='+file+'&at=128&connection='+portCapture;
  await evaluate('history.replaceState(null,"",'+JSON.stringify(hash)+')');
  const beforeReload = mock.previews.length;
  await rpc('Page.reload');
  await wait(()=>mock.previews.length>beforeReload,'load the port link after identification');
  await matches('#archive-pages .archive-line[aria-current="true"]',command('port history 1'));
  assert.equal(mock.previews.at(-1).serial,'');
  assert.equal(await evaluate(q('#d-in')+'.disabled'),true);
  await evaluate(`Object.defineProperty(navigator.clipboard,'writeText',{value:async url=>{window.copiedLine=url;}})`);
  assert.equal(await checkLineLink(portCapture,128,portKey),hash);
  assert.deepEqual(posts.filter(route=>route==='/api/session-send'),[]);
  const receipt={browser:(await rpc('Browser.getVersion')).product,queries:mock.queries,previews:mock.previews,
    lateResponses,writes:0,connections:['fixture-attach-one','fixture-attach-two']};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipt,null,2)+'\n');
  console.log('Command history passed same-board tabs, pagination, archive offset and same-key physical replacement.');
}
module.exports={fixture,run};
