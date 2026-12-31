'use strict';
const {readAsset} = require('../tests/browser_assets');
// Chromium exercises real UI modules; every image/board response is simulated.
const assert=require('node:assert/strict'),fs=require('node:fs'),path=require('node:path'),os=require('node:os'),http=require('node:http');
const {launchBrowser,stopBrowser}=require('./browser_launch');
const root=path.resolve(__dirname,'..'),out=path.resolve(process.argv[2]||'build/image-workspace-browser');fs.mkdirSync(out,{recursive:true});
const workspaceOnly=process.argv.includes('--workspace-only');
const profile=fs.mkdtempSync(path.join(os.tmpdir(),'decklab-directory-ui-')),html=fs.readFileSync(path.join(root,'index.html'),'utf8');
const dialogs=html.slice(html.indexOf('<dialog id="image-store-dialog"'),html.indexOf('<dialog id="probe-settings-dialog"'));
const target={target_id:'fixture-board',target_generation:'fixture-bootrom',serial:'SIMULATED',label:'模拟板卡'};
const nativeTarget={...target,target_id:'fixture-native-board',target_generation:'fixture-native-loader',mode:'loader',present:true};
const osImage={id:'os-fixture',name:'Debian-13-GNOME-K3-v1.0rc1-202611180100.tar.gz',kind:'package',url:'https://images.example/os.tar.gz',size:4000000000,sha256:'a'.repeat(64),state:'ready'};
const firmware={id:'fw-fixture',name:'Debian-13-Firmware-K3-v1.0rc1-202611180055.tar.gz',kind:'package',url:'https://images.example/fw.tar.gz',size:3000000,sha256:'b'.repeat(64),state:'ready'};
const directory={id:'directory-fixture',name:'Debian-custom.directory',size:2000,directory_bytes:12000000000,sha256:'c'.repeat(64),state:'ready'};
const controllerArchive={id:'archive-fixture',name:'Debian-local.tar.gz',size:3000,sha256:'e'.repeat(64),state:'ready'};
const folders=['manual-directory', 'manual-directory\u3000', 'cafe\u0301\n'].map(name=>({name,path:'/data/simulated/'+name}));
const requests=[],downloads=[],edits=[],previews=[],errors=[],shortcutTasks=[];let staged=Buffer.alloc(0), scopedTargetOffline=false, shortcutTest=false;
let delayNextWorkspaceRead=false, releaseWorkspaceRead;
const workspaceReads=[];
const extensionless = [
 {name:'build.1/README',size:68}, {name:'SHA256SUMS',size:150}, {name:'.config',size:0},
 {name:'raw',size:128}, {name:'legacy',size:5}, {name:'overflow',size:1048577},
 {name:'outdated',size:20},
];
const readme='说明\n<em id="raw-text">image</em>\n';
let nativeShortcut=false, nativeControl, releaseNativeCapabilities;
const nativeLookups=[];
let cancelCount=0, cancelPhase='running', releaseCancel;
let directoryImport, directoryStatusQueries=0, cancelRequestId;
const importTask=()=>({id:'cancel-fixture-import',kind:'image-prepare',request_id:cancelRequestId,state:cancelPhase,
  error:cancelPhase==='cancelled'?'模拟镜像导入已取消':'',progress:{phase:'importing-image',done:512,total:1024}});
const prepared=artifact=>({id:'prepare-'+artifact.id,kind:'image-prepare',state:'completed',result:{artifact,preparation:{payload_metadata:[{partition:'rootfs',content:{size:12000000000,filesystem:{type:'ext4'},version:'Debian GNU/Linux 13（模拟）',version_state:'identified'}}]}}});
const server=http.createServer((req,res)=>{requests.push(req.method+' '+req.url);const url=new URL(req.url,'http://localhost');res.setHeader('Cache-Control','no-store');const json=value=>{res.setHeader('Content-Type','application/json');res.end(JSON.stringify(value));};
 if(req.method==='POST'){let body='';req.on('data',c=>body+=c);req.on('end',()=>{try{const p=JSON.parse(body||'{}');
 if(url.pathname==='/api/flash-target')return json({target,capabilities:{supported:true,preparable:true,reset_after_supported:true,loader_sources:['builtin','image'],image_preparation_supported:true,profile:'simulation',modes:['full','partitions'],artifacts:[osImage,firmware],storages:[],
   ...(shortcutTest ? {chip:'k3',nor_workspace_supported:true,storage_inventory_supported:true,binding_revision:1} : {})}});
 if(url.pathname==='/api/task-start' && shortcutTest){
  shortcutTasks.push(p.kind);
  if(p.kind==='hardware-enter-download'){
   assert.equal(p.serial,target.serial);assert.equal(p.connection_id,'fixture-uart');assert.equal(p.wiring_revision,'simulated-wiring');
   if(nativeShortcut){
    assert.equal(p.actor,'web');assert.equal(p.resolve_flash_target,true);assert.equal(p.client_id,'fixture-console-client');
    assert.equal(nativeControl,undefined,'the client must recover the original control request');
    nativeControl={id:'native-control',kind:p.kind,actor:p.actor,request_id:p.request_id,state:'completed',
      targets:[{serial:p.serial,connection_id:p.connection_id}],result:{flash_target:nativeTarget}};
    return json({task:nativeControl});
   }
   scopedTargetOffline=false;return json({task:{id:'shortcut-control',state:'completed'}});
  }
  assert.equal(p.kind,'nor-backup');assert.equal(p.target_id,target.target_id);assert.equal(p.read_system,true);
  return json({task:{id:'shortcut-read',kind:'flash',state:'running',progress:{phase:'reading-system-metadata'},
    flash:{operation:'nor-workspace',write_result:'not-started'}}});
 }
 if(url.pathname==='/api/image-download'){downloads.push(p);const artifact=p.url===osImage.url?osImage:firmware;return json({request_id:p.request_id,task:{id:'download-'+artifact.id,kind:'image-download',state:'completed',targets:[{serial:'',connection_id:'image-downloads'}],result:{artifact,preparation_task:prepared(artifact)}}});}
 if(url.pathname==='/api/image-prepare')return json({task:prepared(p.id===osImage.id?osImage:p.id===firmware.id?firmware:directory)});
 if(url.pathname==='/api/image-workspace'){
  if(p.action==='directories'&&p.directory==='/home/example/private'){
   res.statusCode=400;return json({error:'DeckLab 服务无法访问此路径。Linux 工位可能隔离了家目录。'});
  }
  if(p.action==='directories')return json({ok:true,directory:p.directory,parent:'/data',directories:p.directory==='/data/simulated'?folders:[],archives:p.directory==='/data/simulated'?[{name:controllerArchive.name,path:'/data/simulated/'+controllerArchive.name}]:[]});
  if(p.action==='list')return json({ok:true,directory:'/data/simulated/debian-work',revision:'fixture-revision',editable:p.id!=='cached-source',files:[{name:'partition_universal.json',size:200},{name:'rootfs.ext4',size:12000000000},{name:'factory/FSBL.bin',size:420326},...extensionless]});
  if(p.action==='read'){
   workspaceReads.push(p);
   if(delayNextWorkspaceRead){
    delayNextWorkspaceRead=false;
    releaseWorkspaceRead=()=>{res.setHeader('X-Fixture-Read','stale');json({ok:true,text:'{"format":"gpt","partitions":[{"name":"rootfs","offset":"88M"}]}'});};
    return;
   }
   if(p.path==='build.1/README')return json({ok:true,text:readme});
   if(p.path==='SHA256SUMS')return json({ok:true,text:'a'.repeat(64)+'  README\n'});
   if(p.path==='.config')return json({ok:true,text:''});
   if(p.path==='raw'){res.statusCode=415;return json({error:'文件不是可预览的 UTF-8 文本'});}
   if(p.path==='legacy')return json({ok:true,text:'\x7fELF\0'});
   if(p.path==='outdated'){res.statusCode=409;return json({error:'目录已变化，请刷新文件列表后重试'});}
   return json({ok:true,text:'{"format":"gpt","partitions":[{"name":"rootfs","offset":"1M"}]}'});
  }
  if(p.action==='save'){
   if(!p.lookup_only){
    assert.equal(edits.length,0,'submit the edit once even when the reply is lost');
    edits.push(p);assert.equal(JSON.parse(p.text).partitions[0].offset,'2M');assert.equal(p.revision,'fixture-revision');
    res.statusCode=502;return json({error:'模拟网关丢失已提交的编辑回执'});
   }
   assert.deepEqual(p,{...edits[0],lookup_only:true});
   return json({task:{id:'edit-directory',request_id:p.request_id,state:'completed',
     result:{artifact:directory,preparation_task:prepared(directory)}}});
  }
  if(p.action==='stage'){staged=Buffer.alloc(0);return json({artifact:{id:'replacement-file'}});}
  if(p.action==='replace'){edits.push(p);assert.equal(p.replacement_id,'replacement-file');assert.equal(staged.toString(),'replacement payload');return json({task:{id:'replace-directory',request_id:p.request_id,state:'completed',result:{artifact:directory,preparation_task:prepared(directory)}}});}
  if(p.action==='import'){
   assert.match(p.request_id,/^image-import-/);
   if(p.path==='/data/simulated/cancel-test.tar.gz'){cancelRequestId=p.request_id;return json({task:importTask()});}
   if(p.path==='/data/simulated/'+controllerArchive.name)return json({task:{id:'import-archive',kind:'image-prepare',request_id:p.request_id,state:'completed',result:{artifact:controllerArchive,preparation_task:prepared(controllerArchive)}}});
   assert.equal(p.path,folders[1].path);assert.equal(directoryImport,undefined);
   directoryImport={path:p.path,request_id:p.request_id};
   res.statusCode=502;return json({error:'模拟网关丢失已提交的回执'});
  }
  if(p.action==='import-status'){
   directoryStatusQueries++;
   assert.deepEqual({path:p.path,request_id:p.request_id},directoryImport);
   return json({task:{id:'import-directory',kind:'image-prepare',request_id:p.request_id,state:'completed',
     result:{artifact:directory,preparation_task:prepared(directory)}}});
  }
  if(p.action==='import-archive'){
   assert.equal(p.path,'/data/simulated/'+controllerArchive.name);
   return json({task:{id:'import-ram-archive',kind:'image-prepare',request_id:p.request_id,state:'completed',result:{artifact:controllerArchive,preparation_task:null}}});
  }
 }
 if(url.pathname==='/api/task-cancel'){
  assert.deepEqual(p,{id:'cancel-fixture-import'});cancelCount++;
  releaseCancel=accepted=>{
    if(accepted){cancelPhase='cancelled';return json({ok:true,task:importTask()});}
    res.statusCode=409;json({error:'模拟取消请求未接收'});
  };
  return;
 }
 if(url.pathname==='/api/artifact-append'){assert.equal(p.offset,staged.length);staged=Buffer.concat([staged,Buffer.from(p.data_b64,'base64')]);return json({artifact:{id:p.id,received:staged.length}});}
 if(url.pathname==='/api/artifact-seal')return json({artifact:{id:p.id,state:'ready'}});
 if(url.pathname==='/api/flash-plan'){
  previews.push(p);assert.equal(p.verify,'none');assert.equal(p.reset_after,true);assert.equal(p.firmware_artifact_id,firmware.id);assert.equal(p.loader_source,'builtin');
  return json({plan:{id:'combined-preview',ready:true,mode:'full',verify:p.verify,reset_after:p.reset_after,loader_source:p.loader_source,
    ram_loaders:[{name:'u-boot.itb',size:2000000,sha256:'d'.repeat(64)}],
    components:[{label:'Firmware',name:firmware.name,ready:true},{label:'OS',name:directory.name,ready:true}],
    storage_layouts:[{id:'NOR',label:'NOR',component:'Firmware',size:8388608,partitions:[{name:'fsbl',offset:131072,size:524288}]},
      {id:'scsi:0',label:'UFS / SCSI',component:'OS',size:128000000000,partitions:[]}],
    erase_ranges:[{storage:'NOR',component:'Firmware',offset:0,size:8388608}],
    writes:[{storage:'NOR',component:'Firmware',partition:'fsbl',offset:131072,capacity:524288,size:200000},
      {storage:'scsi:0',component:'OS',kind:'layout',target:'gpt',size:400},
      {storage:'scsi:0',component:'OS',partition:'esp',offset:1048576,capacity:268435456,size:268435456},
      {storage:'scsi:0',component:'OS',partition:'rootfs',offset:269484032,capacity:48000000000,size:12000000000}]}});}
 throw new Error('unexpected mutation '+url.pathname);
 }catch(e){errors.push(e.stack);res.statusCode=500;json({error:e.message});}});return;}
 if(url.pathname==='/'){
  res.setHeader('Content-Type','text/html');
  const scripts=workspaceOnly?['tasks','image-workspaces']:['tasks','image-store','image-workspaces'];
  return res.end(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
   <link rel="stylesheet" href="/static/app.css"><body><p>SIMULATED · 模拟目录、镜像与板卡，无硬件操作</p>${dialogs}
   <script src="/vendor/preact/preact.umd.js"></script>${scripts.map(name=>'<script src="/static/'+name+'.js"></script>').join('')}
   <script type="module">
    ${workspaceOnly?'':"import {flashing} from '/static/flashing.js';"}
    var $=window.$=id=>document.getElementById(id),fmt=n=>n>=1e9?(n/1e9).toFixed(1)+" GB":n>=1e6?(n/1e6).toFixed(1)+" MB":n>=1e3?(n/1e3).toFixed(1)+" KB":n+" B";
    var workspace=window.fixtureWorkspace=DeckLabImageWorkspaces.create({byId:$,fetch:fetch,formatBytes:fmt,copyText:p=>window.copiedPath=p,
      uploadFromBrowser:()=>{if ($('flash-dialog')?.open) $('fl-local').click();}});
    ${workspaceOnly?'':`var store=DeckLabImageStore.create({byId:$,fetch:fetch,formatBytes:fmt});
    window.ui=flashing.create({byId:$,fetch:fetch,formatBytes:fmt,clientId:'fixture-console-client',openImageStore:(choose,picker)=>store.open(choose,picker),
      openImageWorkspace:(artifact,choose,settings)=>workspace.open(artifact,choose,settings)});ui.open();`}
   </script></body></html>`);
 }
 if(url.pathname==='/api/flash-discover')return json({targets:scopedTargetOffline?[]:[target]});
 if(url.pathname==='/api/flash-capabilities'){
  if(!nativeShortcut)return json({supported:false});
  if(!url.searchParams.has('target_id'))return json({supported:false,controlled_download_supported:true,board_serial:target.serial});
  if(url.searchParams.get('target_id')!==nativeTarget.target_id || url.searchParams.get('target_generation')!==nativeTarget.target_generation
      || url.searchParams.get('serial')!==nativeTarget.serial){
   errors.push('unexpected cached USB scope: '+url.search);res.statusCode=409;return json({error:'invalid native target scope'});
  }
  const capabilities={...nativeTarget,supported:true,board_serial:target.serial,chip:'k3',binding_revision:1,
    nor_workspace_supported:true,storage_inventory_supported:true,modes:['full','partitions'],artifacts:[]};
  if(!nativeLookups.length){releaseNativeCapabilities=()=>json({capabilities});nativeLookups.push('held');return;}
  nativeLookups.push('restored');return json({capabilities});
 }
 if(url.pathname==='/api/hardware')return json({actions:['enter-download'],wiring:{revision:'simulated-wiring'}});
 if(url.pathname==='/api/tasks')return json({tasks:[]});
 if(url.pathname==='/api/task'&&url.searchParams.get('id')==='cancel-fixture-import')return json({task:importTask()});
 if(url.pathname==='/api/task'&&nativeControl&&url.searchParams.get('request_id')===nativeControl.request_id
     &&url.searchParams.get('serial')===target.serial)return json({task:nativeControl});
 if(url.pathname==='/api/flash-events')return json({events:[],next_after:0});
 if(url.pathname==='/api/image-catalog')return json({entries:[osImage,firmware],sources:[{id:'public'}]});
 if(url.pathname==='/vendor/preact/preact.umd.js'||/^\/(?:static|vendor\/ace)\/[a-z_-]+\.(js|css)$/.test(url.pathname)){res.setHeader('Content-Type',url.pathname.endsWith('.css')?'text/css':'application/javascript');return res.end(readAsset(url.pathname, root));}
 res.statusCode=404;res.end();
});
let chrome,ws;const delay=ms=>new Promise(r=>setTimeout(r,ms));
(async()=>{await new Promise(r=>server.listen(0,'127.0.0.1',r));const launched=await launchBrowser(profile);chrome=launched.chrome;
 const tab=await(await fetch('http://127.0.0.1:'+launched.port+'/json/new?'+encodeURIComponent('http://127.0.0.1:'+server.address().port),{method:'PUT'})).json();ws=new WebSocket(tab.webSocketDebuggerUrl);await new Promise((r,j)=>{ws.onopen=r;ws.onerror=j;});let id=0;const pending=new Map();
 let staleReadRequest, onStaleReadFinished;
 const staleReadFinished=new Promise(resolve=>{onStaleReadFinished=resolve;});
 ws.onmessage=e=>{
  const m=JSON.parse(e.data);
  if(m.id){const p=pending.get(m.id);pending.delete(m.id);m.error?p.reject(m.error):p.resolve(m.result);}
  else if(m.method==='Runtime.exceptionThrown')errors.push(JSON.stringify(m.params));
  else if(m.method==='Network.responseReceived' && Object.entries(m.params.response.headers)
    .some(([name,value])=>name.toLowerCase()==='x-fixture-read' && value==='stale'))staleReadRequest=m.params.requestId;
  else if(m.method==='Network.loadingFinished' && staleReadRequest===m.params.requestId)onStaleReadFinished(true);
 };
 const rpc=(method,params={})=>new Promise((resolve,reject)=>{const n=++id;pending.set(n,{resolve,reject});ws.send(JSON.stringify({id:n,method,params}));});
 const evaluate=async expression=>{const r=await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true});if(r.exceptionDetails)throw new Error(JSON.stringify(r.exceptionDetails));return r.result.value;};
 const wait=async expression=>{for(let n=0;n<100;n++){if(await evaluate(expression))return;await delay(100);}throw new Error('UI wait failed '+expression+' '+JSON.stringify({errors,requests,ui:await evaluate('({storeOpen:$("image-store-dialog")?.open,storeStatus:$("is-status")?.textContent,source:$("is-source")?.value,flashStatus:$("fl-status")?.textContent,workspaceStatus:$("iw-status")?.textContent})')}));};
 const shot=async name=>{const r=await rpc('Page.captureScreenshot',{format:'png'});fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(r.data,'base64'));};
 await rpc('Runtime.enable');await rpc('Page.enable');await rpc('Network.enable');await rpc('Emulation.setDeviceMetricsOverride',{width:1500,height:1100,deviceScaleFactor:1,mobile:false});
 if(workspaceOnly){
  await wait('!!window.fixtureWorkspace');
  await evaluate(`window.fixtureWorkspace.open(${JSON.stringify(osImage)})`);
  await wait('$("iw-files").textContent.includes("partition_universal.json")');
  const chooseFile=path=>evaluate('[...$("iw-files").querySelectorAll("button")].find(b=>b.title==='+JSON.stringify(path)+').click()');
  assert.deepEqual(workspaceReads,[]);
  await chooseFile('build.1/README');
  assert.equal(await evaluate('$("iw-binary").hidden'),true,'extensionless names are not evidence of binary content');
  await wait('!$("iw-code").hidden && !$("iw-save").disabled');
  assert.deepEqual(workspaceReads,[{action:'read',id:osImage.id,path:'build.1/README',revision:'fixture-revision'}]);
  assert.deepEqual(await evaluate('[$("iw-save").textContent,$("iw-replace").textContent]'),['保存到当前目录','上传并覆盖文件']);
  assert.ok(await evaluate('$("iw-status").textContent.includes("直接修改当前目录")'));
  assert.equal(await evaluate('ace.edit("iw-code").getValue()'),readme);
  assert.equal(await evaluate('ace.edit("iw-code").session.getMode().$id'),'ace/mode/text');
  assert.equal(await evaluate('!!$("raw-text")'),false);
  await shot('plain-text');
  await chooseFile('outdated');
  await wait('$("iw-status").textContent.includes("目录已变化") && $("iw-save").hidden');
  for(const name of ['raw','legacy']){
    await chooseFile(name);
    await wait('!$("iw-binary").hidden && $("iw-save").hidden && $("iw-code").hidden');
    assert.ok(await evaluate('!$("iw-replace").disabled && !$("iw-status").textContent.includes("目录已变化")'));
  }
  const count=workspaceReads.length;
  await chooseFile('overflow');
  await wait('$("iw-editor").innerText.includes("1 MiB") && $("iw-save").hidden');
  await chooseFile('factory/FSBL.bin');
  assert.equal(workspaceReads.length,count,'no request for oversized or known binary files');
  await chooseFile('.config');
  await wait('!$("iw-code").hidden && !$("iw-save").disabled && ace.edit("iw-code").getValue()===""');
  delayNextWorkspaceRead=true;
  await chooseFile('build.1/README');
  for(let n=0;n<50&&!releaseWorkspaceRead;n++)await delay(20);
  assert.ok(releaseWorkspaceRead);
  await chooseFile('SHA256SUMS');
  await wait('!$("iw-code").hidden && ace.edit("iw-code").getValue().endsWith("  README\\n")');
  releaseWorkspaceRead();releaseWorkspaceRead=null;
  const timeout=setTimeout(()=>onStaleReadFinished(false),3000);
  try {assert.equal(await staleReadFinished,true,'the older read must reach Chromium');}
  finally {clearTimeout(timeout);}
  assert.ok(await evaluate('$("iw-name").textContent==="SHA256SUMS" && ace.edit("iw-code").getValue().endsWith("  README\\n")'));
  assert.deepEqual(edits,[]);
  delayNextWorkspaceRead=true;
  await evaluate('document.querySelector(\'#iw-files button[title="partition_universal.json"]\').click()');
  for(let n=0;n<50&&!releaseWorkspaceRead;n++)await delay(20);
  assert.ok(releaseWorkspaceRead,'file contents request is pending');
  await evaluate('$("iw-location").open=true; $("iw-directory").value="/data/simulated"; $("iw-browse").click()');
  await wait('$("iw-directories").textContent.includes("Debian-local.tar.gz") || $("iw-directories").querySelector(".iw-directory-folder")');
  releaseWorkspaceRead();releaseWorkspaceRead=null;
  await wait('!$("iw-code").hidden && window.ace && ace.edit("iw-code").getValue().includes("88M")');
  assert.equal(await evaluate('$("iw-save").disabled'),false);
  await evaluate('window.originalEditor=ace.edit("iw-code"); originalEditor.setValue("kept draft",-1); $("iw-directory").focus(); $("iw-browse").click()');
  await wait('$("iw-status").textContent===""');
  assert.ok(await evaluate('ace.edit("iw-code")===originalEditor && originalEditor.getValue()==="kept draft" && document.activeElement.id==="iw-directory"'));
  await evaluate('$("iw-copy").click()');
  assert.equal(await evaluate('window.copiedPath'),'/data/simulated');
  for (const index of [1, 2]) {
    await evaluate('document.querySelectorAll("#iw-directories .iw-directory-folder")['+index+'].click()');
    await wait('$("iw-status").textContent===""');
    assert.equal(await evaluate('document.querySelector("#iw-directories .iw-directory-head span").title'),folders[index].path);
    await evaluate('$("iw-copy").click()');
    assert.equal(await evaluate('window.copiedPath'),folders[index].path);
    await evaluate('$("iw-directory").value="/data/simulated"; $("iw-directory").dispatchEvent(new Event("input",{bubbles:true})); $("iw-browse").click()');
    await wait('document.querySelector("#iw-directories .iw-directory-folder")');
  }
  await evaluate('$("iw-close").click(); window.fixtureWorkspace.open({id:"cached-source",name:"sample.zip"})');
  await wait('$("iw-files").textContent.includes("README")');
  await chooseFile('build.1/README');
  await wait('!$("iw-code").hidden && !$("iw-save").disabled');
  assert.deepEqual(await evaluate('[$("iw-save").textContent,$("iw-replace").textContent]'),['保存为新镜像版本','上传并替换文件']);
  assert.ok(await evaluate('$("iw-status").textContent.includes("自动创建副本")'));
  await evaluate('document.getElementById("iw-close").click(); window.fixtureWorkspace.open(null, item => {window.chosenImage=item})');
  await wait('$("iw-title").textContent==="从控制机导入镜像"');
  await evaluate(`$("iw-directory").value="/data/simulated/cancel-test.tar.gz"; $("iw-directory").focus();
    $("iw-directory").dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",isComposing:true,bubbles:true,cancelable:true}))`);
  assert.equal(await evaluate('$("iw-cancel").hidden'),true);
  const enter={key:'Enter',code:'Enter',windowsVirtualKeyCode:13,nativeVirtualKeyCode:13};
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',text:'\r',unmodifiedText:'\r',...enter});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',...enter});
  await wait('$("iw-cancel").checkVisibility() && $("iw-close").disabled');
  await evaluate('$("iw-cancel").click(); $("iw-cancel").click()');
  for(let n=0;n<100&&!releaseCancel;n++)await delay(20);
  assert.equal(cancelCount,1,'a pending cancellation produces one request');
  assert.equal(await evaluate('$("iw-cancel").disabled'),true);
  releaseCancel(false);releaseCancel=null;
  await wait('!$("iw-cancel").disabled && $("iw-status").textContent.includes("模拟取消请求未接收")');
  await evaluate('$("iw-cancel").click()');
  for(let n=0;n<100&&!releaseCancel;n++)await delay(20);
  assert.equal(cancelCount,2,'a rejected cancellation is retried only on request');
  releaseCancel(true);releaseCancel=null;
  await wait('$("iw-cancel").hidden && !$("iw-close").disabled && $("iw-status").textContent.includes("模拟镜像导入已取消")');
  assert.equal(await evaluate('$("iw-directory").value'),'/data/simulated/cancel-test.tar.gz');
  assert.equal(await evaluate('window.chosenImage === undefined'),true);
  assert.deepEqual(errors,[]);
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({browser:(await rpc('Browser.getVersion')).product,
    simulated:true,hardware_access:false,extensionless_preview:true,binary_blocked:true,stale_read_ignored:true,
    browse_during_file_read:true,draft_and_focus_preserved:true,
    keyboard_import:true,duplicate_cancel_blocked:true,retry_after_rejection:true,cancelled_task_no_image:true},null,2));
  console.log('Image workspace editor lifecycle and import cancellation passed');
  return;
 }
 await wait('window.ui&&document.querySelector("#fl-store")&&!document.querySelector("#fl-store").disabled');await evaluate('document.querySelector("#fl-store").click()');
 await wait('document.querySelector("#is-list").textContent.includes("同时选择")');
 await evaluate('[...document.querySelectorAll("#is-list button")].find(b=>b.textContent==="下载并使用").click()');
 await wait('document.querySelector("#fl-firmware").value==="fw-fixture"');
 assert.equal(await evaluate('document.querySelector("#fl-plan").disabled'),true);
 assert.ok(!requests.some(r=>r.includes('/api/flash-')));
 await evaluate('document.querySelector("#fl-discover").click()');
 await wait('document.querySelector("#fl-firmware").value==="fw-fixture"&&!document.querySelector("#fl-plan").disabled');assert.equal(downloads.length,2);await shot('paired-images-simulated');
 await evaluate('document.querySelector("#fl-workspace").click()');await wait('document.querySelector("#iw-files").textContent.includes("partition_universal.json")');await evaluate('document.querySelector("#iw-copy").click()');assert.equal(await evaluate('window.copiedPath'),'/data/simulated/debian-work');
 delayNextWorkspaceRead=true;
 await evaluate('document.querySelector(\'#iw-files button[title="partition_universal.json"]\').click()');
 for(let n=0;n<50 && !releaseWorkspaceRead;n++)await delay(20);
 assert.ok(releaseWorkspaceRead,'the first partition read must be pending');
 await evaluate('document.querySelector(\'#iw-files button[title="rootfs.ext4"]\').click()');
 assert.equal(await evaluate('!document.querySelector("#iw-binary").hidden'),true);
 await evaluate('document.querySelector(\'#iw-files button[title="partition_universal.json"]\').click()');
 await wait('!document.querySelector("#iw-code").hidden && window.ace && ace.edit("iw-code").getValue().includes("1M")');
 releaseWorkspaceRead();releaseWorkspaceRead=null;
 const staleReadTimeout=setTimeout(()=>onStaleReadFinished(false),3000);
 try {assert.equal(await staleReadFinished,true,'the older read must reach Chromium');}
 finally {clearTimeout(staleReadTimeout);}
 await evaluate('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)))');
 assert.equal(await evaluate('ace.edit("iw-code").getValue().includes("88M")'),false);
 assert.equal(await evaluate('document.querySelector("#iw-files .iw-folder summary").textContent'),'factory/');
 assert.equal(await evaluate('ace.edit("iw-code").session.getMode().$id'),'ace/mode/json');
 assert.equal(await evaluate('document.querySelector("#iw-files [aria-pressed=true]").title'),'partition_universal.json');
 await evaluate('ace.edit("iw-code").setValue(JSON.stringify({format:"gpt",partitions:[{name:"rootfs",offset:"2M"}]},null,2),-1)');await shot('partition-editor-simulated');await evaluate('document.querySelector("#iw-save").click()');
 await wait('!document.querySelector("#image-workspace-dialog").open&&document.querySelector("#fl-artifact").value==="directory-fixture"');assert.equal(edits.length,1);assert.equal(await evaluate('document.querySelector("#fl-firmware").value'),firmware.id);
 await evaluate('document.querySelector("#fl-workspace").click()');await wait('document.querySelector("#iw-files").textContent.includes("rootfs.ext4")');await evaluate('[...document.querySelectorAll("#iw-files button")].find(b=>b.textContent.startsWith("rootfs.ext4")).click()');
 await evaluate('(()=>{const d=new DataTransfer();d.items.add(new File(["replacement payload"],"rootfs.ext4"));const input=document.querySelector("#iw-upload");input.files=d.files;input.dispatchEvent(new Event("change"));})()');await wait('!document.querySelector("#image-workspace-dialog").open');assert.equal(edits.length,2);
 await evaluate('var loader=document.querySelector("#fl-loader-source"); if(loader.value!=="builtin"||loader.disabled) throw Error("missing default loader"); loader.value="image"; loader.dispatchEvent(new Event("change")); if(loader.value!=="image") throw Error("image loader unavailable"); loader.value="builtin"; loader.dispatchEvent(new Event("change")); document.querySelector("#fl-plan").click()');await wait('document.querySelector("#fl-preview").textContent.includes("Firmware")&&document.querySelector("#fl-preview").textContent.includes("Debian-custom.directory")');assert.equal(previews.length,1);
 assert.equal(await evaluate('document.querySelectorAll("#fl-preview .fl-map").length'),2);
 assert.equal(await evaluate('document.querySelector("#fl-preview .fl-map-track [data-kind=erase]").style.width'),'100%');
 const ratio=await evaluate('parseFloat([...document.querySelectorAll("#fl-preview .fl-map-track [data-kind=write]")].find(el=>el.textContent==="rootfs").style.width)');
 assert.equal(ratio,9.375);
 assert.deepEqual(await evaluate('[...document.querySelectorAll("#fl-preview .fl-map-review")].map(m=>[...m.querySelectorAll(".fl-lane-label")].map(l=>l.textContent))'),[['现有分区','擦除上限','将写入'],['新分区','将写入']]);
 assert.ok(await evaluate('document.querySelector("#fl-preview").textContent.includes("重写 GPT 分区表")'));
 assert.ok(await evaluate('document.querySelectorAll("#fl-preview .fl-map-boundary").length >= 5'));
 assert.ok(await evaluate(`[...document.querySelectorAll("#fl-preview .fl-map-track [data-kind=partition] b")].some(b => b.textContent==="rootfs" && b.getBoundingClientRect().top < b.parentNode.getBoundingClientRect().bottom)`));
 await evaluate(`document.querySelectorAll("#fl-preview .fl-map details")[1].open=true; [...document.querySelectorAll("#fl-preview .fl-map-legend li strong")].find(label=>label.textContent==="esp").parentNode.focus()`);
 assert.equal(await evaluate(`document.querySelector('#fl-preview [data-highlight="true"] b').textContent`),'esp');
 await evaluate('document.querySelectorAll("#fl-preview .fl-map details")[1].open=false;document.querySelector("#fl-preview .fl-map").scrollIntoView({block:"center",behavior:"instant"})');
 await wait('document.querySelector("#fl-preview .fl-map").getBoundingClientRect().bottom < innerHeight - 80');await shot('combined-preview-simulated');
 assert.equal(await evaluate('document.querySelector("#fl-setup").getClientRects().length'),0);
 assert.equal(await evaluate('document.querySelector("#fl-start").getClientRects().length'),1);
 await evaluate('document.querySelector("#fl-edit").click()');
 assert.equal(await evaluate('document.querySelector("#fl-start").disabled'),true);
 await evaluate('document.querySelector("#fl-directory").click();document.querySelector("#iw-directory").value="/data/simulated";document.querySelector("#iw-browse").click()');
 await wait('document.querySelector("#iw-directories").textContent.includes("Debian-local.tar.gz")');
 assert.equal(await evaluate('document.querySelector("#iw-title").textContent'),'从控制机导入镜像');
 assert.ok(await evaluate('!document.querySelector("#iw-import-hint").hidden && document.querySelector("#iw-import-hint").textContent.includes("直接读取原文件")'));
 await evaluate('$("iw-directory").value="/home/example/private"; $("iw-browse").click()');
 await wait('$("iw-status").textContent.includes("家目录")');
 assert.ok(await evaluate('$("iw-directories").hidden && !$("iw-directories").textContent.includes("Debian-local.tar.gz")'));
 await evaluate('$("fl-files").addEventListener("click", e => {e.preventDefault();window.selectedFile=true;},{once:true});$("iw-browser-upload").click()');
 await wait('!$("image-workspace-dialog").open && window.selectedFile');
 await evaluate('$("fl-directory").click();$("iw-directory").value="/data/simulated";$("iw-browse").click()');
 await wait('$("iw-directories").textContent.includes("Debian-local.tar.gz")');
 await evaluate('document.querySelector("#iw-directories .iw-directory-archive[title=\'/data/simulated/Debian-local.tar.gz\']").click()');
 await wait('!document.querySelector("#image-workspace-dialog").open&&document.querySelector("#fl-artifact").value==="archive-fixture"');
 await evaluate('document.querySelector("#fl-directory").click();document.querySelector("#iw-directory").value="/data/simulated";document.querySelector("#iw-browse").click()');
 await wait('document.querySelector("#iw-directories .iw-directory-folder")?.title==="/data/simulated/manual-directory"');
 await evaluate('document.querySelectorAll("#iw-directories .iw-directory-folder")[1].click()');
 await wait('document.querySelector("#iw-directories .iw-directory-head span").title==='+JSON.stringify(folders[1].path));
 await evaluate('document.querySelector("#iw-directories .iw-use-directory").click()');
 await wait('!document.querySelector("#image-workspace-dialog").open&&document.querySelector("#fl-artifact").value==="directory-fixture"');
 assert.ok(directoryImport,'the browser recovered the directory task after a dropped submission response');
 assert.equal(directoryStatusQueries,1);
 await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});assert.equal(await evaluate('document.querySelector("#flash-dialog").scrollWidth<=document.querySelector("#flash-dialog").clientWidth+1'),true);await shot('mobile-pair-simulated');
 await evaluate('document.querySelector("#fl-workspace").click()');
 await wait('document.querySelector("#iw-files button") !== null');
 await evaluate('[...document.querySelectorAll("#iw-files button")].find(b=>b.textContent.startsWith("partition_universal.json")).click()');
 await wait('!document.querySelector("#iw-code").hidden');
 assert.ok(await evaluate('document.querySelector("#image-workspace-dialog").scrollWidth <= document.querySelector("#image-workspace-dialog").clientWidth + 1'));
 await shot('mobile-workspace-simulated');
 await evaluate('document.querySelector("#iw-close").click()');
 await evaluate('document.querySelector("#fl-close").click();ui.open(null,null,false,"ram")');
 assert.equal(await evaluate('document.querySelector("#fl-directory").getClientRects().length'),1);
 await evaluate('document.querySelector("#fl-directory").click()');
 assert.equal(await evaluate('document.querySelector("#iw-directory").placeholder'),'镜像包的绝对路径');
 await evaluate('document.querySelector("#iw-directory").value="/data/simulated/Debian-local.tar.gz";document.querySelector("#iw-import").click()');
 await wait('!document.querySelector("#image-workspace-dialog").open&&document.querySelector("#fl-artifact").value==="archive-fixture"');
 await evaluate('document.querySelector("#fl-close").click();ui.open(null,null,false,"fast")');
 assert.equal(await evaluate('$("fl-connect").getBoundingClientRect().top < $("fl-fast").getBoundingClientRect().top'),true);
 assert.equal(await evaluate('$("fl-fast-disk").closest(".fl-section").id'), 'fl-connect');
 await evaluate('document.querySelector("#fl-fast-store").click()');
 await wait('[...document.querySelectorAll("#is-list button")].some(b=>b.textContent==="填入 URL")');
 assert.equal(await evaluate('document.querySelector("#is-list").textContent.includes("Firmware")'),true);
 await evaluate('[...document.querySelectorAll("#is-list button")].find(b=>b.textContent==="填入 URL").click()');
 await wait('!document.querySelector("#image-store-dialog").open&&document.querySelector("#fl-fast-url").value==="https://images.example/os.tar.gz"');
 assert.equal(downloads.length,2);
 assert.ok(!requests.includes('POST /api/flash-stream'));
 scopedTargetOffline=true;
 await evaluate('$("fl-close").click(); ui.open({key:"fixture-console",serial:"SIMULATED",label:"模拟开发板",chip:"k3",connection_id:"fixture-uart"},null,false,"normal");');
 await wait('!$("fl-prepare-board").disabled && $("fl-prepare-board").textContent.startsWith("进入下载模式")');
 assert.equal(await evaluate('$("fl-board-name").textContent'), '模拟开发板');
 assert.equal(await evaluate('$("fl-board-identity").textContent'), 'K3 · SN SIMULATED');
 assert.equal(await evaluate('$("fl-target-picker").hidden'),true);
 assert.equal(await evaluate('$("fl-connect").getBoundingClientRect().top < $("fl-image-section").getBoundingClientRect().top'),true);
 assert.equal(await evaluate('$("fl-prepare-board").getBoundingClientRect().bottom < document.querySelector(".fl-actions").getBoundingClientRect().top'),true);
 await shot('device-first-mobile-simulated');
 await rpc('Emulation.setDeviceMetricsOverride',{width:1500,height:1100,deviceScaleFactor:1,mobile:false});
 await shot('device-first-simulated');
 shortcutTest=true;
 await evaluate('$("fl-prepare-board").click();$("fl-prepare-board").click()');
 await wait('$("fl-prepare-board").checkVisibility() && !$("fl-prepare-board").disabled && $("fl-prepare-board").textContent.startsWith("读取设备存储")');
 assert.deepEqual(shortcutTasks,['hardware-enter-download']);
 await evaluate('$("fl-prepare-board").click()');
 await wait('$("fl-read-status").checkVisibility() && !$("fl-cache").disabled');
 assert.equal(await evaluate('$("fl-reenter-dialog").open'),false);
 assert.equal(await evaluate('$("fl-prepare-board").checkVisibility()'),false);
 assert.deepEqual(shortcutTasks,['hardware-enter-download','nor-backup']);
 await evaluate('$("fl-close").click(); ui.open()');
 await wait('$("flash-dialog").dataset.entry === "home" && !$("fl-target-picker").hidden');
 assert.equal(await evaluate('!!($("fl-image-section").compareDocumentPosition($("fl-connect")) & Node.DOCUMENT_POSITION_FOLLOWING)'),true);
 assert.equal(requests.filter(request => request === 'POST /api/task-start').length,2);

 nativeShortcut=true;scopedTargetOffline=true;
 const nativeBoard={key:'fixture-console',serial:target.serial,label:'模拟开发板',chip:'k3',connection_id:'fixture-uart'};
 const savedRequest='sessionStorage.getItem("decklab-controlled-download:SIMULATED")';
 const count=prefix=>requests.filter(request=>request.startsWith(prefix)).length;
 const probes=count('POST /api/flash-target'), previewsBefore=count('POST /api/flash-plan');
 await evaluate('$("fl-close").click(); ui.open('+JSON.stringify(nativeBoard)+',null,false,"normal")');
 await wait('!$("fl-prepare-board").disabled && $("fl-prepare-board").textContent.includes("进入下载模式")');
 await evaluate('$("fl-prepare-board").click()');
 await wait('$("fl-reenter-dialog").open');
 assert.equal(count('POST /api/task-start'),2,'the original owner has to confirm this control request');
 await evaluate('$("fl-reenter-submit").click();$("fl-reenter-submit").click()');
 for(let n=0;n<100&&!releaseNativeCapabilities;n++)await delay(20);
 assert.ok(releaseNativeCapabilities,'cached USB validation is pending');
 assert.equal(JSON.parse(await evaluate(savedRequest)).request_id,nativeControl.request_id);
 await evaluate('$("fl-close").click()');
 releaseNativeCapabilities();releaseNativeCapabilities=null;
 await wait('performance.getEntriesByType("resource").some(entry=>entry.name.includes("target_generation=fixture-native-loader"))');
 assert.ok(await evaluate(savedRequest),'closing the page keeps the original control request');
 assert.equal(count('POST /api/flash-target'),probes);
 await evaluate('window.beforeControlReload=true');
 await rpc('Page.reload',{ignoreCache:true});
 await wait('!window.beforeControlReload && !!window.ui');
 await evaluate('ui.open('+JSON.stringify({...nativeBoard,connection_id:'fixture-uart-after-reload'})+',null,false,"normal")');
 await wait('$("fl-status").textContent.includes("已进入下载模式")');
 assert.deepEqual(nativeLookups,['held','restored']);
 assert.equal(count('GET /api/task?request_id='+nativeControl.request_id+'&serial='+target.serial),1);
 assert.equal(await evaluate(savedRequest),null);
 assert.equal(count('POST /api/task-start'),3,'recover without resubmitting the board control or a disk task');
 assert.equal(count('POST /api/flash-target'),probes);
 assert.equal(count('POST /api/flash-plan'),previewsBefore);
 assert.equal(count('POST /api/flash-stream'),0);
 await shot('controlled-download-recovered');

 assert.deepEqual(errors,[]);fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({simulated:true,hardware_access:false,automatic_optional_firmware_association:true,paired_downloads:downloads.length,copy_host_path:true,edit_partition_table:true,stale_workspace_read_ignored:true,replace_partition_file:true,control_host_directory_selection:true,control_host_archive_selection:true,directory_import_receipt_recovered:directoryStatusQueries===1,combined_preview:true,fast_flash_store_url:true,device_first_layout:true,home_image_first_layout:true,download_shortcut_tasks:shortcutTasks,native_request_recovered:nativeControl.request_id,native_cached_usb_reads:nativeLookups,no_write_submitted:true,mobile_fits:true},null,2));console.log('Image workspaces, legacy download shortcut and original native control recovery passed');
})().catch(e=>{console.error(e);process.exitCode=1;}).finally(async()=>{if(releaseWorkspaceRead)releaseWorkspaceRead();if(releaseNativeCapabilities)releaseNativeCapabilities();if(ws)ws.close();await stopBrowser(chrome);server.close();await fs.promises.rm(profile,{recursive:true,force:true,maxRetries:10,retryDelay:100});});
