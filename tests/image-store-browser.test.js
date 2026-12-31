'use strict';
const {hasAsset, readAsset} = require('./browser_assets');
// Real Chromium/UI; synthetic catalog metadata only. No collector, download or board.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {launchBrowser, stopBrowser} = require('../tools/browser_launch');
const root = path.resolve(__dirname, '..');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-image-store-'));
const directory = (name, prefix) => ({name, path: prefix + name + '/', kind:'directory'});
const image = name => ({name,kind:'package',url:'https://images.example.test/'+name,size:2048});
const tree = {
  '':[directory('k3','')],
  'k3/':[directory('version','k3/'),directory('daily','k3/'),directory('custom','k3/')],
  'k3/custom/':[directory('boards','k3/custom/'),image('Bianbu-Desktop-K3.zip'),image('openEuler-K3.tar.gz'),image('factory.zip')],
  'k3/custom/boards/':[image('sample-board.tar.gz')],
  'k3/version/':[directory('bianbu','k3/version/'),directory('debian','k3/version/')],
  'k3/version/bianbu/':['v4.0rc2', 'v4.0.8', 'v4.0rc11', 'v4.0.10', 'v4.0'].map(name => directory(name, 'k3/version/bianbu/')),
  'k3/version/bianbu/v4.0.10/':[image('Bianbu-LXQt-K3-v4.0.10.tar.gz'),image('Bianbu-LXQt-UEFI-K3-v4.0.10.tar.gz'),image('Bianbu-Minimal-K3-v4.0.10.tar.gz'),image('unsupported.img.gz')],
  'k3/version/bianbu/v4.0.8/':[image('Bianbu-LXQt-K3-v4.0.8.tar.gz')],
  'k3/version/debian/':[image('Debian-13-GNOME-K3-202611161345.tar.gz')],
  'k3/daily/':[directory('20261116','k3/daily/'),directory('20261117','k3/daily/')],
  'k3/daily/20261117/':[directory('cloud','k3/daily/20261117/'),image('Bianbu-LXQt-K3-20261117032354.tar.gz'),image('Debian-13-GNOME-K3-202611170510.tar.gz'),image('Debian-13-Firmware-K3-202611170457.tar.gz')],
  'k3/daily/20261117/cloud/':[image('Bianbu-Cloud-K3-202611170510.tar.gz'),image('Debian-13-Cloud-K3-202611170510.tar.gz')],
  'k3/daily/20261116/':[image('Bianbu-LXQt-K3-20261116032354.tar.gz')]
};
const visited = [], errors = [];
const bootstrap = `
DeckLabI18n.setLocale('zh-CN');
const $ = id => document.getElementById(id);
window.storageRequests = [];
window.storageOwner = true;
let cleaned = false;
const GiB = 1024 ** 3;
function storageFetch(url, init) {
  if (url !== '/api/image-workspace') return window.fetch(url, init);
  const data = JSON.parse(init.body);
  storageRequests.push(data);
  if (window.unsupportedStorage) return Response.json({error:'Unsupported action'}, {status:400});
  if (data.action === 'clear-cache') {
    if (window.changedSelection) return Response.json({error:'Conflict'}, {status:409});
    cleaned = true;
    throw new Error('Simulate a lost response after the cleanup');
  }
  const images = Math.round((cleaned ? 12.21 : 41.71) * GiB);
  const workdirs = Math.round(12.28 * GiB), temporary = Math.round(0.44 * GiB);
  const used = images + workdirs + temporary;
  const response = Response.json({
    disk:{available:true, total:1800*GiB, free:296*GiB, margin:GiB/4},
    flash:{limit:64*GiB, images, workdirs, temporary, used, reserved:0, remaining:64*GiB-used,
      available:64*GiB-used, expansion_limit:32*GiB},
    transfers:{limit:32*GiB, used:7.5*GiB, count:5, max_files:128, max_file:8*GiB, pending:0},
    reclaim:cleaned ? {status:'protected',bytes:0,count:0,in_use:2,unverified:2,revision:''} :
      {status:'ready',bytes:29.5*GiB,count:7,in_use:2,unverified:2,revision:'c'.repeat(64)}
  });
  if (window.delayStorage) return new Promise(resolve => {window.resolveStorage=()=>resolve(response);});
  return response;
}
window.store = DeckLabImageStore.create({byId:$,fetch:storageFetch,formatBytes:DeckLabUI.formatBytes,
  canManageStorage:()=>window.storageOwner});
store.setOrganizationAvailable(true, true);
store.open(); window.fixtureReady=true;
`;
const scripts = ['static/i18n.js','static/ui-common.js','vendor/preact/preact.umd.js','static/tasks.js','static/image-store.js'];
const server = http.createServer((req,res) => {
  const url = new URL(req.url,'http://fixture');
  if (url.pathname === '/') {
    res.setHeader('Content-Type','text/html; charset=utf-8');
    res.end(fs.readFileSync(path.join(root,'index.html'),'utf8').replace(/<script\b[^>]*>[\s\S]*?<\/script>/g,'')
      .replace('</body>',scripts.map(file=>'<script src="/'+file+'"></script>').join('')+'<script src="/fixture.js"></script></body>')); return;
  }
  if(url.pathname === '/fixture.js'){res.setHeader('Content-Type','text/javascript');res.end(bootstrap);return;}
  if(url.pathname === '/api/image-catalog') {
    const directory = url.searchParams.get('path') || ''; visited.push(directory);
    if(!Object.hasOwn(tree,directory)){res.statusCode=404;res.end(JSON.stringify({error:'Unknown fixture path: '+directory}));return;}
    res.setHeader('Content-Type','application/json');res.end(JSON.stringify({entries:tree[directory]}));return;
  }
  const filename = path.resolve(root,'.'+url.pathname);
  if(!filename.startsWith(root+path.sep)||!/^\/(static|vendor)\//.test(url.pathname)||!hasAsset(url.pathname, root)){res.statusCode=404;res.end();return;}
  res.setHeader('Content-Type',filename.endsWith('.js')?'text/javascript':filename.endsWith('.css')?'text/css':'image/svg+xml');
  res.end(readAsset(url.pathname, root));
});
let chrome,ws;
(async()=>{
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const launched=await launchBrowser(profile);chrome=launched.chrome;
  const address='http://127.0.0.1:'+server.address().port;
  const tab=await(await fetch('http://127.0.0.1:'+launched.port+'/json/new?'+encodeURIComponent(address),{method:'PUT'})).json();
  ws=new WebSocket(tab.webSocketDebuggerUrl);await new Promise(resolve=>{ws.onopen=resolve;});
  let sequence=0;const pending=new Map();
  ws.onmessage=event=>{
    const message=JSON.parse(event.data);
    if(message.id){const item=pending.get(message.id);pending.delete(message.id);if(message.error)item.reject(new Error(JSON.stringify(message.error)));else item.resolve(message.result);}
    else if(message.method==='Runtime.exceptionThrown')errors.push(message.params.exceptionDetails.text);
  };
  const rpc=(method,params={})=>new Promise((resolve,reject)=>{const id=++sequence;pending.set(id,{resolve,reject});ws.send(JSON.stringify({id,method,params}));});
  const evaluate=async expression=>{
    const value=await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true,userGesture:true});
    if(value.exceptionDetails)throw new Error(JSON.stringify(value.exceptionDetails));return value.result.value;
  };
  async function until(expression){for(let n=0;n<150;n++){if(await evaluate(expression))return;await new Promise(resolve=>setTimeout(resolve,40));}throw new Error('Timed out: '+expression+' '+await evaluate('document.getElementById("is-status").textContent'));}
  const click=async(id,label)=>evaluate(`Array.from(document.getElementById(${JSON.stringify(id)}).querySelectorAll('button')).find(node=>node.textContent===${JSON.stringify(label)}).click()`);
  await rpc('Runtime.enable');await rpc('Page.enable');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1280,height:960,deviceScaleFactor:1,mobile:false});
  await until('window.fixtureReady && !document.getElementById("is-refresh").disabled');
  await until('document.getElementById("is-list").textContent.includes("v4.0.10")');
  assert.deepEqual(await evaluate('[...document.querySelectorAll("#is-version option")].map(option=>option.textContent)'),
    ['v4.0.10 · 最新', 'v4.0.8', 'v4.0', 'v4.0rc11', 'v4.0rc2']);
  assert.equal(await evaluate('document.querySelector("#is-source").value'), 'internal');
  assert.equal(await evaluate('document.querySelector("#is-source option").value'), 'internal');
  assert.ok(!visited.includes('k3/custom/'));
  await click('is-channel','定制');
  await until('!document.querySelector("#is-refresh").disabled && document.querySelector("#is-list").textContent.includes("factory.zip")');
  assert.equal(await evaluate('document.querySelector("#is-version-label")'),null);
  assert.equal(await evaluate('document.querySelector("#is-search").placeholder'),'搜索当前目录');
  assert.ok(!visited.includes('k3/custom/boards/'));
  const output=path.join(root,'build','image-store-ui');fs.mkdirSync(output,{recursive:true});
  async function screenshot(name){const result=await rpc('Page.captureScreenshot',{format:'png'});fs.writeFileSync(path.join(output,name),Buffer.from(result.data,'base64'));}
  await screenshot('custom.png');
  await click('is-list','boards/');
  await until('document.querySelector("#is-list").textContent.includes("sample-board.tar.gz")');
  await rpc('Page.reload');
  await until('window.fixtureReady && document.querySelector("#is-list").textContent.includes("sample-board.tar.gz")');
  assert.equal(await evaluate('document.querySelector("#is-path select").value'),'k3/custom/boards/');
  await evaluate('document.querySelector("#is-source").value="public";document.querySelector("#is-source").dispatchEvent(new Event("change"))');
  await until('!document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("v4.0.10")');
  assert.equal(await evaluate('document.querySelector("#is-channel").textContent.includes("定制")'),false);
  assert.equal(await evaluate('document.getElementById("is-list").textContent.includes("unsupported.img")'),false);
  assert.ok(!visited.includes('k3/version/bianbu/v4.0.8/'));
  assert.ok(!visited.includes('k3/daily/20261116/'));
  const screenshots=path.join(root,'build','image-store-browser');fs.mkdirSync(screenshots,{recursive:true});
  fs.writeFileSync(path.join(screenshots,'desktop.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await evaluate(`
    window.chosenVariant = [...document.querySelectorAll('#is-variants button')].find(node => node.textContent === 'Minimal');
    window.chosenVariant.focus();
    window.chosenVariant.click();
  `);
  assert.equal(await evaluate('document.getElementById("is-list").textContent.includes("LXQt")'),false);
  assert.equal(await evaluate('document.activeElement === window.chosenVariant && window.chosenVariant.getAttribute("aria-pressed") === "true"'),true);
  await click('is-variants','全部变体');
  await screenshot('desktop.png');
  assert.deepEqual(await evaluate('storageRequests'), []);
  await evaluate('window.delayStorage=true; $("is-storage").click()');
  await until('!!window.resolveStorage');
  await evaluate('$("storage-close").click(); window.delayStorage=false; $("is-storage").click()');
  await until('$("image-storage-dialog").textContent.includes("9.57 GiB")');
  assert.ok(await evaluate('["41.71 GiB","12.28 GiB","296 GiB","29.5 GiB"].every(value=>$("image-storage-dialog").textContent.includes(value))'));
  assert.deepEqual(await evaluate('[...document.querySelectorAll(".storage-counts span")].map(el=>el.textContent)'), ['可清理 7','占用中 2','无法核实 2']);
  await screenshot('storage.png');
  await evaluate('window.confirm=()=>false; $("storage-clear").click()');
  assert.equal(await evaluate('storageRequests.length'), 2);
  await evaluate('window.confirm=()=>true; window.changedSelection=true; $("storage-clear").click()');
  await until('$("storage-status").textContent.includes("重新核对")');
  assert.equal(await evaluate('storageRequests.length'), 4);
  await evaluate('window.changedSelection=false');
  await evaluate('window.confirm=()=>true; $("storage-clear").click()');
  await until('$("image-storage-dialog").textContent.includes("39.07 GiB")');
  assert.ok(await evaluate('$("image-storage-dialog").textContent.includes("没有有效回执")'));
  await evaluate('window.resolveStorage()');
  assert.ok(await evaluate('$("storage-status").textContent.includes("未确认") && $("storage-clear").disabled'));
  assert.deepEqual(await evaluate('storageRequests'), [
    {action:'usage'}, {action:'usage'}, {action:'clear-cache',revision:'c'.repeat(64)}, {action:'usage'},
    {action:'clear-cache',revision:'c'.repeat(64)}, {action:'usage'}
  ]);
  await evaluate('window.unsupportedStorage=true; $("storage-refresh").click()');
  await until('$("storage-status").textContent.includes("无法读取磁盘占用")');
  assert.ok(await evaluate('!$("storage-clear")'));
  await evaluate('window.unsupportedStorage=false');
  await evaluate('$("storage-close").click()');
  assert.ok(await evaluate('$("image-store-dialog").open'));
  await click('is-channel','Daily');
  await until('!document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("20261117")');
  await click('is-os','Debian');
  await until('!document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("GNOME")');
  assert.equal(await evaluate('document.getElementById("is-list").textContent.includes("Bianbu")'),false);
  assert.ok(!visited.includes('k3/daily/20261117/cloud/'));
  await click('is-list','cloud/');
  await until('!document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("Debian-13-Cloud")');
  assert.equal(await evaluate('document.getElementById("is-catalog").hidden'),false);
  assert.equal(await evaluate('document.getElementById("is-version").value'),'day:20261117');
  assert.equal(await evaluate('document.getElementById("is-list").textContent.includes("Bianbu")'),false);
  await screenshot('cloud.png');
  await evaluate('document.querySelector("#is-search").value="Cloud";document.querySelector("#is-search").dispatchEvent(new Event("input"));document.querySelector("#is-close").click()');
  await rpc('Page.reload');
  await until('window.fixtureReady && !document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("Debian-13-Cloud")');
  assert.equal(await evaluate('document.querySelector("#is-source").value'), 'public');
  assert.equal(await evaluate('document.getElementById("is-search").value'),'Cloud');
  assert.equal(await evaluate('document.getElementById("is-version").value'),'day:20261117');
  await evaluate('document.querySelector("#is-search").value="";document.querySelector("#is-search").dispatchEvent(new Event("input"))');
  await evaluate('const folder=document.querySelector("#is-path select");folder.value="";folder.dispatchEvent(new Event("change"))');
  await until('!document.getElementById("is-refresh").disabled && document.getElementById("is-list").textContent.includes("Firmware")');
  assert.equal(await evaluate('document.getElementById("is-catalog").hidden'),false);
  await click('is-variants','Firmware');
  assert.equal(await evaluate('document.getElementById("is-list").textContent.includes("GNOME")'),false);
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.equal(await evaluate('document.getElementById("image-store-dialog").scrollWidth <= document.getElementById("image-store-dialog").clientWidth'),true);
  await screenshot('mobile.png');
  await evaluate('$("is-storage").click()');
  await until('$("image-storage-dialog").textContent.includes("9.57 GiB")');
  assert.ok(await evaluate('$("image-storage-dialog").scrollWidth <= $("image-storage-dialog").clientWidth + 1'));
  await screenshot('storage-mobile.png');
  await evaluate('$("storage-close").click()');
  fs.writeFileSync(path.join(screenshots,'mobile.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await evaluate('document.getElementById("is-version").value="day:20261116";document.getElementById("is-version").dispatchEvent(new Event("change"))');
  await until('!document.getElementById("is-refresh").disabled');
  assert.equal(await evaluate('document.querySelectorAll("#is-list .is-row").length'),0);
  await evaluate('DeckLabI18n.setLocale("en")');
  await evaluate('$("is-storage").click()');
  await until('$("image-storage-dialog").textContent.includes("9.57 GiB")');
  await until('$("image-storage-dialog").textContent.includes("Disk usage")');
  await until('$("image-storage-dialog").textContent.includes("Unverified 2")');
  const reason = await evaluate('DeckLabI18n.translate("刷机缓存额度不足。请在「镜像商店 → 磁盘占用」查看可清理的缓存。本次准备额度 9.57 GiB，原包 2.00 GiB，最多可展开 7.57 GiB。（诊断 aabbccddeeff）")');
  assert.match(reason, /Preparation budget 9.57 GiB.*7.57 GiB.*Diagnostic aabbccddeeff/);
  assert.doesNotMatch(reason, /[\u4e00-\u9fff]/);
  await screenshot('storage-en.png');
  await evaluate('$("storage-close").click(); $("is-close").click(); window.storageOwner=false; store.open()');
  assert.ok(await evaluate('!$("is-storage") || $("is-storage").hidden'));
  assert.equal(await evaluate('document.getElementById("is-os").getAttribute("aria-label")'),'Operating system');
  assert.deepEqual(errors,[]);
  console.log('Image-store Chromium passed: OS/channel/history/variants, nested cloud navigation/return, numeric ordering, unsupported formats, no historical crawl, desktop/mobile and i18n.');
})().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{
  if (ws) ws.close();
  await stopBrowser(chrome);
  await new Promise(resolve => server.close(resolve));
  await fs.promises.rm(profile, {recursive:true, force:true, maxRetries:10, retryDelay:100});
});
