'use strict';
const {readAsset} = require('./browser_assets');
const assert=require('node:assert/strict'), vm=require('node:vm');
const {prepareElements, loadPreact}=require('./preact-dom');
class Element {
  constructor(tag='div'){this.tagName=tag;this.children=[];this.events={};this.dataset={};this.value='';this.disabled=false;this.open=false;this.hidden=false;this._text='';this.onclick=this.onchange=this.oninput=this.ontoggle=null;}
  get options(){return this.children;}
  set textContent(value){this._text=value;this.children=[];} get textContent(){return this._text+this.children.map(c=>c.textContent).join('');}
  appendChild(node){return this.insertBefore(node,null);}
  insertBefore(node, before){
    if(node===before)return node;
    node.parentNode?.removeChild(node);
    const index=this.children.indexOf(before);
    this.children.splice(index<0?this.children.length:index,0,node);
    node.parentNode=this;
    return node;
  }
  setAttribute(name,value){this[name]=value;}
  removeAttribute(name){delete this[name];}
  addEventListener(name,fn){this.events[name]=fn;} showModal(){this.open=true;} close(){this.open=false;}
  fire(name='click'){return this.events[name]?.call(this,{type:name,currentTarget:this,target:this});}
}
prepareElements(Element);
const flush=()=>new Promise(resolve=>setImmediate(resolve));
function setup(request, storage=new Map()){
  const dialog = new Element('dialog');
  function find(node, id) {
    if (node.id === id) return node;
    for (const child of node.children || []) {
      const found = find(child, id);
      if (found) return found;
    }
  }
  const ids = new Proxy({'image-store-dialog':dialog}, {get:(target, id) => target[id] || find(dialog,id)});
  let consent=false;const watches=[],opened=[];
  const polling = new Map();
  const window={crypto:{randomUUID:()=> 'fixture-request'}, confirm:()=>consent,
    localStorage:{getItem:key=>storage.get(key),setItem:(key,value)=>storage.set(key,value)}};
  async function fetch(url, options) {
    let data;
    if (url.startsWith('/api/task?')) {
      const id = new URL(url,'http://fixture').searchParams.get('id');
      if (!polling.has(id)) {
        const respond = task => polling.get(id)({task:{id, ...task}});
        watches.push({
          update:task => respond({state:'running', ...task}),
          resolve:result => respond({state:'completed', result}),
        });
      }
      data = await new Promise(resolve => polling.set(id, resolve));
    } else {
      const payload = options.body ? JSON.parse(options.body) : undefined;
      data = await request(url, payload);
      if (url === '/api/image-download' && data.task) {
        data = {...data, request_id:payload.request_id, task:{
          kind:'image-download', targets:[{serial:'', connection_id:'image-downloads'}], ...data.task,
        }};
      }
    }
    return {ok:true, status:200, json:async () => data};
  }
  const document={createElement:tag=>new Element(tag),createElementNS:(_,tag)=>new Element(tag)};
  const sandbox={window,document,setTimeout:setImmediate};
  loadPreact(sandbox);
  window.preact=sandbox.preact;
  vm.runInNewContext(readAsset('static/image-store.js').toString(),sandbox);
  const store=window.DeckLabImageStore.create({byId:id=>ids[id],fetch,formatBytes:n=>n+' bytes',openTaskDetails:id=>opened.push(id)});
  function buttons(node=ids['is-list']){return (node.children||[]).flatMap(n=>[n,...buttons(n)]).filter(n=>n.events?.click);}
  return {ids,store,buttons,watches,opened,consent:value=>{consent=value;},source:async value=>{ids['is-source'].value=value;ids['is-source'].fire('change');await flush();}};
}
(async()=>{
  const historyRequests=[];
  const history=setup(url=>{ historyRequests.push(url); return Promise.resolve(url.endsWith('history=1')
    ? {tasks:[{id:'failed-download',kind:'image-download',state:'failed',result:{download:{name:'firmware.itb'}}}]}
    : {entries:[]}); });
  history.store.open();await flush();
  assert.equal(history.ids['is-task-history'].open,false);
  assert.ok(!historyRequests.some(url=>url.endsWith('history=1')));
  history.ids['is-task-history'].open=true;history.ids['is-task-history'].fire('toggle');await flush();
  assert.match(history.ids['is-task-list'].textContent,/firmware\.itb.*失败/);
  history.buttons(history.ids['is-task-list'])[0].fire();
  assert.deepEqual(history.opened,['failed-download']);
  const organization=setup(()=>Promise.resolve({sources:[{id:'public'}],entries:[]}));
  const option=organization.ids['is-source'].options.find(option=>option.value==='internal');
  organization.store.open();await flush();assert.equal(option.disabled,true);
  const configured=setup(()=>Promise.resolve({sources:[{id:'public'},{id:'internal'}],entries:[]}));
  const configuredOption=configured.ids['is-source'].options.find(option=>option.value==='internal');
  assert.equal(configuredOption.disabled,true);
  configured.store.open();await flush();assert.equal(configuredOption.disabled,false);
  // A station on a private network can use its configured source even
  // when the public catalog is unreachable. A late error must stay hidden.
  let refusePublic;
  const requests=[];
  const offline=setup(url=>{
    requests.push(url);
    if(url.includes('source=public'))return new Promise((_,reject)=>{refusePublic=reject;});
    return Promise.resolve({sources:[{id:'internal'}],entries:[]});
  });
  offline.store.open();await flush();
  const internal=offline.ids['is-source'].options.find(option=>option.value==='internal');
  assert.equal(internal.disabled,true);
  offline.store.setOrganizationAvailable(true);
  assert.equal(internal.disabled,false);
  await offline.source('internal');
  refusePublic(new Error('public unavailable'));await flush();
  assert.equal(requests.length,2);
  assert.match(requests[1],/source=internal/);
  assert.equal(offline.ids['is-source'].value,'internal');
  assert.doesNotMatch(offline.ids['image-store-dialog'].textContent,/public unavailable/);
  const migrated=new Map([['decklab-image-store-views',JSON.stringify({store:{source:'public',path:'old/',version:'v1'}})]]);
  const preferredCalls=[];
  const index=url=>{preferredCalls.push(url);return Promise.resolve({sources:[{id:'public'},{id:'internal'}],entries:[]});};
  const preferred=setup(index,migrated);
  preferred.store.setOrganizationAvailable(true,true);
  preferred.store.open();await flush();
  assert.deepEqual(preferredCalls,['/api/image-catalog?source=internal&path=']);
  assert.equal(preferred.ids['is-source'].options[0].value,'internal');
  preferred.ids['is-close'].fire();
  const unconfigured=setup(url=>{
    assert.equal(url,'/api/image-catalog?source=public&path=');
    return Promise.resolve({sources:[{id:'public'}], entries:[]});
  },new Map(migrated));
  unconfigured.store.setOrganizationAvailable(false,false);
  unconfigured.store.open();await flush();
  assert.equal(unconfigured.ids['is-source'].value,'public');
  preferred.store.open();await flush();
  assert.equal(preferred.ids['is-source'].value,'internal');
  await preferred.source('public');
  preferred.ids['is-close'].fire();
  const remembered=setup(index,migrated);
  remembered.store.setOrganizationAvailable(true,true);
  remembered.store.open();await flush();
  assert.equal(remembered.ids['is-source'].value,'public');
  const internalPicker=setup(index);
  internalPicker.store.setOrganizationAvailable(true,true);
  internalPicker.store.open(()=>{}, {streamURL:()=>true});await flush();
  assert.equal(internalPicker.ids['is-source'].value,'internal');
  internalPicker.store.open(()=>{}, {source:'public'});await flush();
  assert.equal(internalPicker.ids['is-source'].value,'public');
  internalPicker.store.open(()=>{}, {fileOnly:true});await flush();
  assert.equal(internalPicker.ids['is-source'].value,'local');
  const community=setup(index);
  community.store.setOrganizationAvailable(true,false);
  community.store.open();await flush();
  assert.equal(community.ids['is-source'].value,'public');
  let latePublic;
  const lateCatalog=setup(url=>url.includes('source=public')?new Promise(resolve=>{latePublic=resolve;}):index(url));
  lateCatalog.store.open();await flush();
  lateCatalog.store.setOrganizationAvailable(true,true);await flush();
  latePublic({sources:[{id:'public'}],entries:[{name:'old.itb',kind:'payload'}]});await flush();
  assert.equal(lateCatalog.ids['is-source'].value,'internal');
  assert.doesNotMatch(lateCatalog.ids['is-list'].textContent,/old\.itb/);
  const streamImage={name:'Debian-13-GNOME-K1.tar.gz',kind:'package',url:'https://repo.example/os.tar.gz'};
  const streamCalls=[];let streamChoice;
  const stream=setup((url,payload)=>{
    streamCalls.push({url,payload});
    return Promise.resolve({entries:[streamImage,
      {name:'Debian-13-Firmware-K1.tar.gz',kind:'package',url:'https://repo.example/firmware.tar.gz'},
      {name:'Another.zip',kind:'package',url:'https://repo.example/other.zip'}]});
  });
  const localOption=stream.ids['is-source'].options.find(option=>option.value==='local');
  stream.store.open(item=>{streamChoice=item;},{streamURL:url=>url.endsWith('.tar.gz'),chip:'k1'});await flush();
  assert.equal(stream.ids['is-platform'].value,'k1');
  assert.equal(localOption.disabled,true);
  assert.deepEqual(stream.buttons().map(node=>node.textContent),['填入 URL']);
  assert.equal(stream.ids['is-list'].children.length,1);
  stream.buttons()[0].fire();assert.equal(streamChoice,streamImage);
  assert.equal(stream.ids['image-store-dialog'].open,false);
  assert.ok(streamCalls.every(call=>!call.payload&&call.url.startsWith('/api/image-catalog')));
  stream.store.open();await flush();assert.equal(localOption.disabled,false);
  let resolvePublic;
  const stale=setup(url=> url.startsWith('/api/image-library')?Promise.resolve({artifacts:[{id:'ready',name:'cached.img',size:1}],tasks:[]}):new Promise(resolve=>{resolvePublic=resolve;}));
  stale.store.open();await stale.source('local');resolvePublic({entries:[{name:'stale.img',kind:'disk-image',url:'https://old'}]});await flush();
  assert.ok(stale.ids['is-list'].textContent.includes('cached.img'));assert.ok(!stale.ids['is-list'].textContent.includes('stale.img'));
  const calls=[],item={name:'opensbi.itb',kind:'partition-file',url:'https://repo/opensbi.itb'};
  const download=setup((url,payload)=>{calls.push({url,payload});return Promise.resolve(url.startsWith('/api/image-catalog')?{entries:[item]}:{task:{id:'existing-task',state:'running'}});});
  download.store.open();await flush();let button=download.buttons().find(n=>n.textContent==='下载到控制机');button.fire();button.fire();await flush();
  assert.equal(calls.filter(c=>c.url==='/api/image-download').length,1);assert.equal(download.watches.length,1);
  const cancel=download.buttons(download.ids['is-downloads']).find(n=>n.textContent==='取消下载');
  download.watches[0].update({progress:{done:20,total:40}});await flush();
  assert.equal(download.buttons(download.ids['is-downloads']).find(n=>n.textContent==='取消下载'),cancel);
  assert.match(download.ids['is-downloads'].textContent,/20 bytes \/ 40 bytes/);
  download.ids['is-close'].fire();cancel.fire();await flush();
  assert.equal(calls.find(c=>c.url==='/api/task-cancel').payload.id,'existing-task');
  const attempts=[];
  const unknown=setup((url,payload)=>{
    if(url.startsWith('/api/image-catalog'))return Promise.resolve({entries:[item]});
    assert.equal(url,'/api/image-download');
    attempts.push(payload);
    return Promise.reject(new Error('lost response'));
  });
  unknown.store.open();await flush();button=unknown.buttons().find(n=>n.textContent==='下载到控制机');button.fire();await flush();button.fire();await flush();
  assert.equal(attempts.length,3);
  assert.equal(attempts[0].lookup_only,undefined);
  assert.deepEqual({...attempts[1]}, {...attempts[0],lookup_only:true});
  assert.deepEqual(attempts[2], attempts[1]);
  assert.match(unknown.ids['is-status'].textContent,/提交结果待核对.*fixture-request/);
  let deleted=0,selected=0;
  const local=setup(url=>{
    if(url==='/api/artifact-delete'){
      deleted++;
      return Promise.resolve({ok:true,artifact:{id:'cache',state:'deleted'},image_cache:{status:'removed',released_bytes:700}});
    }
    return Promise.resolve({artifacts:[{id:'cache',name:'local.itb',size:1}],tasks:[]});
  });
  local.store.open(()=>{selected++;});await local.source('local');
  local.buttons().find(n=>n.textContent==='删除').fire();assert.equal(deleted,0);
  local.consent(true);local.buttons().find(n=>n.textContent==='删除').fire();await flush();assert.equal(deleted,1);
  assert.match(local.ids['is-status'].textContent,/镜像已删除.*解包缓存已清理.*700 bytes/);
  local.buttons().find(n=>n.textContent==='使用').fire();assert.equal(selected,1);assert.equal(local.ids['image-store-dialog'].open,false);
  const wrongReceipt=setup(url=>Promise.resolve(url==='/api/artifact-delete'
    ? {ok:true,artifact:{id:'other',state:'deleted'},image_cache:{status:'removed',released_bytes:700}}
    : {artifacts:[{id:'original',name:'keep.tar',size:1}],tasks:[]}));
  wrongReceipt.store.open();await wrongReceipt.source('local');wrongReceipt.consent(true);
  wrongReceipt.buttons().find(n=>n.textContent==='删除').fire();await flush();
  assert.match(wrongReceipt.ids['is-status'].textContent,/删除结果未确认/);
  // A library reopened while the collector is still checking a worker
  // follows the interrupted task and never loops on a rejected task read.
  {
    const original={id:'f'.repeat(24),state:'claimed',name:'Debian-K3.tar.gz',size:12,
      preparation_task:{id:'b'.repeat(24),kind:'image-prepare',state:'interrupted',image_recovery_pending:true,
        flash:{recovery_required:true}}};
    const requests=[];
    const resuming=setup((url,payload)=>{
      requests.push([url,payload]);
      return Promise.resolve({artifacts:[original]});
    });
    resuming.store.open(null,{source:'local'});await flush();
    assert.match(resuming.ids['is-list'].textContent,/正在自动恢复镜像准备/);
    assert.doesNotMatch(resuming.ids['is-downloads'].textContent,/取消准备/);
    assert.equal(resuming.watches.length,1);
    resuming.watches[0].update({id:'mismatched'});
    await flush();await flush();
    assert.deepEqual(requests.map(([url])=>url),['/api/image-library?group=fastboot-sequences']);
  }
  const classified=setup(()=>Promise.resolve({artifacts:[
    {id:'debian',name:'Debian-13-GNOME-K3-v1.0rc3.tar.gz',size:1},
    {id:'buildroot',name:'k1-buildroot.zip',size:1},
    {id:'firmware',name:'Debian-13-Firmware-K3.tar.gz',size:1},
    {id:'other',name:'system.tar.gz',size:1}
  ]}));
  classified.store.open(null,{source:'local'});await flush();
  assert.equal(classified.ids['is-local-filters'].hidden,false);
  const chip=classified.ids['is-local-chip'], system=classified.ids['is-local-os'], flavor=classified.ids['is-local-variant'];
  assert.ok(chip.children.some(option=>option.value==='未知芯片'));
  assert.ok(system.children.some(option=>option.value==='Buildroot'));
  chip.value='K3';chip.fire('change');flavor.value='GNOME';flavor.fire('change');
  assert.match(classified.ids['is-list'].textContent,/Debian-13-GNOME/);
  assert.doesNotMatch(classified.ids['is-list'].textContent,/Firmware|buildroot|system\.tar/);
  classified.ids['is-close'].fire();classified.store.open(null,{source:'local'});await flush();
  assert.equal(classified.ids['is-local-chip'].value,'K3');
  assert.equal(classified.ids['is-local-variant'].value,'GNOME');
  const fwPicker=setup(()=>Promise.resolve({artifacts:[
    {id:'primary',name:'os.tar.gz'},{id:'custom',name:'nightly.zip'},{id:'payload',name:'boot.bin'}],tasks:[]}));
  let picked;
  fwPicker.store.open(item=>{picked=item;},{firmwareOnly:true,excludeId:'primary'});await flush();
  assert.equal(fwPicker.ids['is-source'].value,'local');
  assert.ok(fwPicker.ids['is-list'].textContent.includes('nightly.zip'));
  assert.doesNotMatch(fwPicker.ids['is-list'].textContent,/os\.tar|boot\.bin/);
  fwPicker.buttons().find(n=>n.textContent==='使用').fire();assert.equal(picked.id,'custom');
  const pairedOS={name:'Debian-13-GNOME-K3-v1.0rc1-202611180100.tar.gz',kind:'package',url:'https://repo/os.tar.gz'};
  const pairedFW={name:'Debian-13-Firmware-K3-v1.0rc1-202611180055.tar.gz',kind:'package',url:'https://repo/fw.tar.gz'};
  let pairChoice;const pairCalls=[];
  const paired=setup((url,payload)=>{pairCalls.push({url,payload});return Promise.resolve(url.startsWith('/api/image-catalog')?{entries:[pairedOS,pairedFW]}:{task:{id:payload.name,state:'running'}});});
  paired.store.open(value=>{pairChoice=value;});await flush();
  assert.ok(paired.ids['is-list'].textContent.includes('同时选择'));
  paired.buttons().find(n=>n.textContent==='下载并使用').fire();await flush();
  assert.equal(pairCalls.filter(c=>c.url==='/api/image-download').length,2);assert.equal(paired.watches.length,2);
  paired.watches[0].resolve({artifact:{id:'os-selected',name:pairedOS.name}});paired.watches[1].resolve({artifact:{id:'fw-selected',name:pairedFW.name}});await flush();await flush();
  assert.equal(pairChoice.id,'os-selected');assert.equal(pairChoice.firmware.id,'fw-selected');
  let streamedPair;
  const olderFirmware = {...pairedFW, name:'Debian-13-Firmware-K3-v1.0rc1-202611150055.tar.gz'};
  const streamVersion = setup(() => Promise.resolve({entries:[pairedOS,olderFirmware]}));
  streamVersion.store.open(item => { streamedPair = item; }, {streamURL:url => url.endsWith('.tar.gz')});
  await flush();
  assert.equal(streamVersion.ids['is-list'].children.length, 1);
  assert.match(streamVersion.ids['is-list'].textContent, /配套 Firmware.*Debian-13-Firmware-K3/);
  streamVersion.buttons()[0].fire();
  assert.equal(streamedPair.url, pairedOS.url);
  assert.deepEqual(streamedPair, pairedOS);
  let firmwareChoice;
  const firmwareCalls = [];
  const firmwareFromStream = setup((url,payload) => {
    firmwareCalls.push({url,payload});
    return Promise.resolve({entries:[pairedOS,pairedFW]});
  });
  firmwareFromStream.store.open(item => { firmwareChoice = item; },
    {streamURL:url => url.endsWith('.tar.gz'),streamFirmware:true});
  await flush();
  firmwareFromStream.buttons().find(node => node.textContent === '填入固件 URL').fire();await flush();
  assert.equal(firmwareChoice.url, pairedFW.url);
  assert.equal(firmwareChoice.norFirmware, true);
  assert.equal(firmwareCalls.some(call => call.payload), false);
  let cachedPair;
  const savedPair=setup((url,payload)=>Promise.resolve(url.startsWith('/api/image-catalog')
    ? {entries:[{...pairedOS,download_state:'cached'},{...pairedFW,download_state:'cached'}]}
    : {task:{id:payload.name,state:'completed',result:{artifact:{id:payload.name,name:payload.name}}}}));
  savedPair.store.open(artifact=>{cachedPair=artifact;});await flush();
  savedPair.buttons().find(n=>n.textContent==='使用缓存').fire();await flush();
  assert.equal(cachedPair.id,pairedOS.name);assert.equal(cachedPair.firmware.id,pairedFW.name);
  assert.equal(savedPair.watches.length,0);assert.equal(savedPair.ids['is-downloads'].children.length,0);
  const k1FirmwareA={...pairedFW,name:'Debian-13-Firmware-K1-v1.0rc1-202611170426.tar.gz',url:'https://repo/fw-a.tar.gz'};
  const k1FirmwareB={...pairedFW,name:'Debian-13-Firmware-K1-v1.0rc1-202611172244.tar.gz',url:'https://repo/fw-b.tar.gz'};
  const k1OsA={...pairedOS,name:'Debian-13-GNOME-K1-v1.0rc1-202611170438.tar.gz',url:'https://repo/os-a.tar.gz'};
  const k1OsB={...pairedOS,name:'Debian-13-GNOME-K1-v1.0rc1-202611172255.tar.gz',url:'https://repo/os-b.tar.gz'};
  const versioned=setup(()=>Promise.resolve({entries:[k1FirmwareA,k1FirmwareB,k1OsA,k1OsB]}));
  versioned.store.open();await flush();
  for(const [os,firmware] of [[k1OsA,k1FirmwareA],[k1OsB,k1FirmwareB]]){
    const row=versioned.ids['is-list'].children.find(node=>node.children[0].children[0].textContent===os.name);
    assert.ok(row.textContent.includes('同时选择 '+firmware.name));
  }
  const ambiguous=setup(()=>Promise.resolve({entries:[k1OsB,k1FirmwareB,{...k1FirmwareB,url:'https://repo/duplicate.tar.gz'}]}));
  ambiguous.store.open();await flush();assert.ok(!ambiguous.ids['is-list'].textContent.includes('同时选择'));
  let crossBoardChoice;
  const crossBoard=setup(()=>Promise.resolve({artifacts:[{id:'prepared-on-a',name:'Debian.tar.gz',size:100,
    serial:'BOARD-A',state:'claimed',preparation_task:{id:'preparation-a',kind:'image-prepare',state:'running'}}],tasks:[]}));
  crossBoard.store.open(value=>{crossBoardChoice=value;},{source:'local',serial:'BOARD-B'});await flush();
  const usePrepared=crossBoard.buttons().find(n=>n.textContent==='使用');
  assert.equal(!!usePrepared.disabled,false);usePrepared.fire();assert.equal(crossBoardChoice.id,'prepared-on-a');
  const archive={id:'archive',name:'firmware.tar.gz',kind:'package',url:'https://repo/firmware.tar.gz',size:100};
  const scoped=setup(url=>Promise.resolve(url.startsWith('/api/image-catalog')?{entries:[archive,item]}:{artifacts:[archive,{id:'raw',name:'opensbi.itb',size:1}],tasks:[]}));
  scoped.store.open(()=>{}, {fileOnly:true,partition:'opensbi'});await flush();
  assert.equal(scoped.ids['is-source'].value,'local');
  await scoped.source('public');
  assert.ok(!scoped.ids['is-list'].textContent.includes('firmware.tar.gz'));
  assert.ok(scoped.ids['is-list'].textContent.includes('opensbi.itb'));
  await scoped.source('local');assert.ok(!scoped.ids['is-list'].textContent.includes('firmware.tar.gz'));
  assert.ok(scoped.ids['is-list'].textContent.includes('opensbi.itb'));
  function autoHarness(){return setup(url=>Promise.resolve(url.startsWith('/api/image-catalog')?{entries:[item,{...item,name:'other.itb',url:'https://repo/other.itb'}]}:{task:{id:url==='never'?'none':Math.random().toString(),state:'running'}}));}
  const auto=autoHarness();let chosen=null;
  auto.store.open(value=>{chosen=value;});await flush();
  auto.buttons().find(n=>n.textContent==='下载并使用').fire();await flush();
  auto.watches[0].resolve({artifact:{id:'downloaded',name:'image.img',state:'ready'}});await flush();
  assert.equal(chosen.id,'downloaded');assert.equal(auto.ids['image-store-dialog'].open,false);
  const staleDownload=autoHarness();let oldChoices=0,newChoices=0;
  staleDownload.store.open(()=>{oldChoices++;});await flush();staleDownload.buttons().find(n=>n.textContent==='下载并使用').fire();await flush();
  staleDownload.ids['is-close'].fire();staleDownload.store.open(()=>{newChoices++;});await flush();
  staleDownload.watches[0].resolve({artifact:{id:'old-download',name:'image.img'}});await flush();
  assert.equal(oldChoices,0);assert.equal(newChoices,0);assert.equal(staleDownload.ids['image-store-dialog'].open,true);
  const latest=autoHarness();let latestChoice=null;
  latest.store.open(value=>{latestChoice=value;});await flush();
  latest.buttons().filter(n=>n.textContent==='下载并使用').forEach(n=>n.fire());await flush();
  latest.watches[0].resolve({artifact:{id:'first',name:'image.img'}});await flush();assert.equal(latestChoice,null);
  latest.watches[1].resolve({artifact:{id:'second',name:'other.img'}});await flush();assert.equal(latestChoice.id,'second');
  const changed=autoHarness();
  changed.store.open(()=>{throw new Error('target changed');});await flush();changed.buttons().find(n=>n.textContent==='下载并使用').fire();await flush();
  changed.watches[0].resolve({artifact:{id:'changed',name:'image.img'}});await flush();
  assert.equal(changed.ids['image-store-dialog'].open,true);assert.equal(changed.ids['is-status'].textContent,'target changed');
  assert.ok(!changed.ids['is-downloads'].textContent.includes('已返回当前选择'));
  const initial=[];
  const sourced=setup(url=>{initial.push(url);return Promise.resolve(url.startsWith('/api/image-library')?{artifacts:[],tasks:[]}:{entries:[]});});
  sourced.store.open(()=>{},{source:'local'});await flush();assert.equal(sourced.ids['is-source'].value,'local');
  assert.equal(initial[0],'/api/image-library?group=fastboot-sequences');
  sourced.store.open(()=>{},{source:'public'});await flush();assert.equal(sourced.ids['is-source'].value,'public');
  assert.ok(initial[1].startsWith('/api/image-catalog?source=public'));
  sourced.store.open(()=>{},{source:'local',fileOnly:true});await flush();
  assert.equal(initial[2],'/api/image-library');
  const dir=(name,path)=>({name,path,kind:'directory'});
  const pkg=(name)=>({name,kind:'package',url:'https://images.example.test/'+name});
  // A Debian test plan has its own chip and feed, even after browsing a
  // different release. A late result must not overwrite a changed selection.
  {
    const release = {...pairedOS,path:pairedOS.name};
    const earlier = pkg('Debian-13-Desktop-K3-v0.9.tar.gz');
    const sources = {
      '':[dir('k3','k3/')],
      'k3/':[dir('version','k3/version/'),dir('daily','k3/daily/')],
      'k3/version/':[dir('debian','k3/version/debian/')],
      'k3/version/debian/':[pkg('Debian-13-Desktop-K3-202612310101.tar.gz'),release,pairedFW,earlier,
        pkg('Debian-13-Firmware-K3-v1.1.tar.gz'),pkg('Debian-13-GNOME-K1-v3.0.tar.gz'),pkg('Ubuntu-K3-v4.0.tar.gz')],
      'k3/daily/':[dir('20261119','k3/daily/20261119/'),dir('20261120','k3/daily/20261120/')],
      'k3/daily/20261120/':[pkg('Ubuntu-K3-20261120.zip'),pkg('Debian-13-Firmware-K3-20261120.zip')],
      'k3/daily/20261119/':[pkg('Debian-13-Minimal-K3-20261119.zip')]
    };
    const requests = [];
    let selected,mode='pending',preparation;
    const scoped=setup(async (url,body)=>{
      const {pathname,searchParams}=new URL(url,'http://fixture');
      if (pathname==='/api/image-catalog') {
        const path=searchParams.get('path') || '';
        requests.push(path);
        assert.ok(Object.hasOwn(sources,path),path);
        return {entries:sources[path]};
      }
      if (pathname==='/api/image-library') return {artifacts:preparation?[preparation]:[],tasks:[]};
      if (pathname==='/api/image-prepare') {
        requests.push('prepare');
        const artifact={id:body.id,sha256:'a'.repeat(64)};
        preparation={...artifact,preparation_task:{id:'p',kind:'image-prepare',state:'completed',result:{artifact}}};
        throw new Error('lost first reply');
      }
      assert.equal(pathname,'/api/image-download');
      requests.push(body.name);
      const id=body.name===pairedFW.name?'b':'a';
      const artifact={id:id.repeat(24),name:body.name,sha256:id.repeat(64),state:'ready'};
      const result={artifact:mode==='wrong'?{...artifact,sha256:'0'.repeat(64)}:artifact};
      const preparation_task=mode==='lost'?undefined:{id:'prep-'+id,kind:'image-prepare',state:mode==='pending'?'running':'completed',result};
      if (mode==='resumed') return {task:{id:'download-'+id,state:'completed',result:{artifact,
        preparation_task:{id:'c'.repeat(24),kind:'image-prepare',state:'interrupted',outcome:'unknown',
          flash:{...details,attempt_id:'c'.repeat(24),recovery_confirmation:{attempt_id:'c'.repeat(24),
            actor:'collector',process_stopped_confirmed:true,retry_task_id:'d'.repeat(24)}}}}}};
      return {task:{id:'download-'+id,state:'completed',result:{artifact,preparation_task}}};
    });
    const open=async channel=>{
      scoped.store.open(v=>{selected=v;},{chip:'k3',debianChannel:channel});await flush();await flush();
    };
    const pick=()=>scoped.buttons().find(n=>n.textContent==='下载并使用'||n.textContent==='使用缓存').fire();
    const checkbox=el=>el.type==='checkbox'?el:el.children?.map(checkbox).find(Boolean);
    await open('version');
    const shown=scoped.ids['is-list'];
    assert.ok(shown.textContent.includes(pairedOS.name)&&shown.textContent.includes(pairedFW.name),shown.textContent);
    assert.equal(scoped.ids['is-version'].options.length,3);
    assert.equal(requests.some(v=>v.includes('daily')),false);
    assert.equal(!!checkbox(shown).checked,false);
    pick();await flush();await flush();
    assert.deepEqual(requests.filter(v=>v.includes('.gz')),[pairedOS.name]);
    assert.ok(scoped.buttons().some(n=>n.disabled&&n.textContent==='正在准备镜像…'));
    const version=scoped.ids['is-version'];
    version.value=version.options.find(n=>n.textContent.includes('v0.9')).value;
    version.fire('change');await flush();
    const original={id:'a'.repeat(24),name:pairedOS.name,sha256:'a'.repeat(64)};
    scoped.watches[0].resolve({artifact:original});await flush();await flush();
    assert.equal(selected,undefined);
    assert.ok(shown.textContent.includes(earlier.name));
    mode='wrong';pick();await flush();await flush();
    assert.equal(selected,undefined);
    assert.match(scoped.ids['is-status'].textContent,/准备好|核对/);
    mode='lost';pick();await flush();await flush();
    assert.equal(selected.name,earlier.name);
    assert.equal(selected.preparation_task.state,'completed');
    assert.equal(requests.filter(v=>v==='prepare').length,1);
    const details={operation:'image-preparation',native_image_prepare:true,image_sha256:original.sha256,
      artifact_id:original.id,cleanup_confirmed:true,write_result:'not-started',recovery_required:false};
    mode='resumed';selected=undefined;
    await open('version');
    pick();await flush();await flush();
    assert.equal(scoped.watches.length,2);
    scoped.watches[1].update({kind:'image-prepare',state:'completed',outcome:'acknowledged',
      flash:{...details,attempt_id:'d'.repeat(24),retry_of:'c'.repeat(24)},result:{artifact:original}});
    await flush();await flush();
    assert.equal(selected.preparation_task.id,'d'.repeat(24));
    assert.equal(selected.name,pairedOS.name);
    assert.equal(requests.filter(v=>v==='prepare').length,1);
    mode='complete';selected=undefined;
    await open('version');
    const fw=checkbox(shown);fw.checked=true;fw.fire('change');await flush();
    pick();await flush();await flush();
    assert.equal(selected.name,pairedOS.name);
    assert.equal(selected.firmware.name,pairedFW.name);
    await open('daily');
    assert.equal(scoped.ids['is-version'].value,'day:20261119');
    assert.match(shown.textContent,/Minimal-K3-20261119/);
    // A newer daily may be a versioned archive alongside date folders.
    sources['k3/daily/'].push(pkg('Debian-13-Desktop-K3-v1.0.2-202611210520.tar.gz'),
      pkg('Debian-13-GNOME-K3-v1.0.3-202611180545.tar.gz'));
    await open('daily');
    assert.match(shown.textContent,/Desktop-K3-v1\.0\.2-20261121/);
    assert.equal(scoped.ids['is-version'].value,'files:v1.0.2 · 20261121');
  }
  const tree={
    '':[dir('k3','k3/'),dir('k1','k1/')],
    'k3/':[dir('version','k3/version/'),dir('daily','k3/daily/')],
    'k3/version/':[dir('bianbu','k3/version/bianbu/'),dir('debian','k3/version/debian/')],
    'k3/daily/':[dir('20261116','k3/daily/20261116/'),dir('20261117','k3/daily/20261117/'),dir('debian','k3/daily/debian/')],
    'k3/daily/debian/':[dir('13','k3/daily/debian/13/')],
    'k3/daily/debian/13/':[dir('20261117','k3/daily/debian/13/20261117/'),dir('20261115','k3/daily/debian/13/20261115/')],
    'k3/daily/debian/13/20261117/':[pkg('Debian-13-Minimal-K3-202611170600.tar.gz')],
    'k3/version/bianbu/':['4.0rc10','v4.0.8','v4.0.10','4.0rc2','v4.0.10rc1','v4.0beta2','v4.0alpha1','v4.0','4.0.0','v4.0.1','v3.9.99']
      .map(name=>dir(name,'k3/version/bianbu/'+name+'/')).concat([pkg('Bianbu-LXQt-K3-v4.0rc11-20260514.tar.gz')]),
    'k3/version/bianbu/v4.0.10/':[pkg('Bianbu-LXQt-K3-v4.0.10.tar.gz'),pkg('Bianbu-Minimal-UEFI-K3-v4.0.10.tar.gz'),pkg('bad.img.gz'),pkg('bad.img.zip')],
    'k3/version/bianbu/v4.0.8/':[pkg('Bianbu-LXQt-K3-v4.0.8.tar.gz')],
    'k3/version/debian/':[pkg('Debian-13-GNOME-K3-202607301654.tar.gz'),pkg('Debian-13-GNOME-K3-202605140900.tar.gz')],
    'k3/daily/20261117/':[dir('cloud','k3/daily/20261117/cloud/'),pkg('Bianbu-LXQt-K3-20261117032354.tar.gz'),pkg('Debian-13-GNOME-K3-202611170510.tar.gz'),pkg('Debian-13-Firmware-K3-202611170457.tar.gz')],
    'k3/daily/20261117/cloud/':[dir('nested','k3/daily/20261117/cloud/nested/'),pkg('Bianbu-Cloud-K3-202611170510.tar.gz'),pkg('Debian-13-Cloud-K3-202611170510.tar.gz')],
    'k3/daily/20261117/cloud/nested/':[pkg('Debian-13-Cloud-K3-202611170600.tar.gz')],
    'k3/daily/20261116/':[pkg('Bianbu-Minimal-K3-20261116032354.tar.gz')],
    'k1/':[dir('version','k1/version/')],
    'k1/version/':[dir('buildroot','k1/version/buildroot/')],
    'k1/version/buildroot/':[dir('v1.0','k1/version/buildroot/v1.0/')],
    'k1/version/buildroot/v1.0/':[pkg('Buildroot-K1-v1.0.zip')]
  };
  const visited=[];
  const viewStorage=new Map();
  const catalogue=url=>{
    const target=new URL(url,'http://fixture');const path=target.searchParams.get('path')||'';
    visited.push(path);assert.ok(Object.hasOwn(tree,path),'unexpected crawl: '+path);
    return Promise.resolve({entries:tree[path]});
  };
  const browse=setup(catalogue,viewStorage);
  async function ready(){for(let n=0;n<20&&browse.ids['is-refresh'].disabled;n++)await flush();assert.equal(browse.ids['is-refresh'].disabled,false,browse.ids['is-status'].textContent);}
  async function clickAt(id,label){const node=browse.buttons(browse.ids[id]).find(n=>n.textContent===label);assert.ok(node,label);node.fire();await ready();}
  browse.store.open();await ready();
  assert.equal(browse.ids['is-catalog'].hidden,false);
  assert.ok(browse.ids['is-list'].textContent.includes('v4.0.10.tar.gz'));
  assert.ok(!browse.ids['is-list'].textContent.includes('.img'));
  assert.equal(browse.ids['is-version'].value,'k3/version/bianbu/v4.0.10/');
  assert.deepEqual(browse.ids['is-version'].options.map(o=>o.value.split('/').filter(Boolean).pop()),
    ['v4.0.10','v4.0.10rc1','v4.0.8','v4.0.1','4.0.0','v4.0','files:v4.0rc11 · 20260514','4.0rc10','4.0rc2','v4.0beta2','v4.0alpha1','v3.9.99']);
  assert.ok(!visited.includes('k3/version/bianbu/v4.0.8/')); // no eager history crawl
  assert.ok(!visited.includes('k3/daily/20261116/'));
  await clickAt('is-variants','Minimal');
  assert.ok(browse.ids['is-list'].textContent.includes('Minimal-UEFI'));
  assert.ok(!browse.ids['is-list'].textContent.includes('LXQt'));
  await clickAt('is-channel','Daily');
  assert.equal(browse.ids['is-version'].value,'day:20261117');
  assert.ok(browse.ids['is-list'].textContent.includes('Bianbu-LXQt'));
  assert.ok(!browse.ids['is-list'].textContent.includes('Debian'));
  browse.ids['is-version'].value='day:20261116';browse.ids['is-version'].fire('change');await ready();
  assert.ok(browse.ids['is-list'].textContent.includes('20261116'));
  await clickAt('is-os','Debian');
  assert.equal(browse.ids['is-version'].value,'day:20261117');
  assert.ok(browse.ids['is-list'].textContent.includes('Firmware'));
  assert.ok(browse.ids['is-list'].textContent.includes('Minimal'));
  assert.equal(browse.ids['is-version'].children.filter(n=>n.value==='day:20261117').length,1);
  assert.ok(!visited.includes('k3/daily/debian/13/20261115/'));
  assert.ok(!browse.ids['is-list'].textContent.includes('Bianbu'));
  assert.ok(!visited.includes('k3/daily/20261117/cloud/')); // no eager subfolder crawl
  await clickAt('is-list','cloud/');
  assert.equal(browse.ids['is-catalog'].hidden,false);
  assert.equal(browse.ids['is-version'].value,'day:20261117');
  assert.ok(browse.ids['is-list'].textContent.includes('Debian-13-Cloud'));
  assert.ok(!browse.ids['is-list'].textContent.includes('Bianbu'));
  assert.ok(browse.buttons(browse.ids['is-os']).find(n=>n.textContent==='Debian')['aria-pressed']==='true');
  await clickAt('is-list','nested/');
  assert.ok(browse.ids['is-list'].textContent.includes('202611170600'));
  assert.equal(browse.ids['is-catalog'].hidden,false);
  browse.ids['is-search'].value='cloud';
  browse.ids['is-search'].fire('input');
  browse.ids['is-list'].scrollTop=40;
  browse.ids['is-close'].fire();
  const reopened=setup(catalogue,viewStorage);
  reopened.store.open(()=>{}, {source:'local'});
  await flush();
  reopened.store.open();await flush();
  assert.equal(reopened.ids['is-version'].value,'day:20261117');
  assert.equal(reopened.ids['is-search'].value,'cloud');
  assert.equal(reopened.ids['is-list'].scrollTop,40);
  assert.ok(reopened.ids['is-list'].textContent.includes('202611170600'));
  browse.store.open();await ready();browse.ids['is-search'].value='';browse.ids['is-search'].fire('input');
  // Back to the selected day's root without changing OS, date or channel.
  const rootFolder=browse.ids['is-path'].children[0].children.find(node=>node.tagName==='select');
  rootFolder.value='';rootFolder.fire('change');await ready();
  assert.equal(browse.ids['is-catalog'].hidden,false);
  assert.equal(browse.ids['is-version'].value,'day:20261117');
  assert.ok(browse.ids['is-list'].textContent.includes('Firmware'));
  assert.ok(!browse.ids['is-list'].textContent.includes('Bianbu'));
  await clickAt('is-channel','版本');
  assert.ok(browse.ids['is-list'].textContent.includes('20260730'));
  assert.ok(!browse.ids['is-list'].textContent.includes('20260514'));
  browse.ids['is-platform'].value='k1';browse.ids['is-platform'].fire('change');await ready();
  assert.ok(browse.ids['is-list'].textContent.includes('Buildroot-K1'));
  assert.equal(browse.buttons(browse.ids['is-channel']).length,1);

  const customTree={
    ...tree,
    'k3/':[...tree['k3/'],dir('custom','k3/custom/')],
    'k3/custom/':[dir('boards','k3/custom/boards/'),pkg('Bianbu-K3-Desktop.zip'),pkg('openEuler-K3.tar.gz'),
      pkg('factory.zip'),pkg('unsupported.img.gz')],
    'k3/custom/boards/':[dir('sample','k3/custom/boards/sample/')],
    'k3/custom/boards/sample/':[pkg('Demo-K3.tar.gz'),pkg('Ubuntu-K3.tar.gz')],
    'k1/':[dir('custom','k1/custom/')],
    'k1/custom/':[pkg('Bianbu-K1-custom.zip')],
  };
  const customStorage=new Map(), customRequests=[];
  const customCatalogue=url=>{
    const params=new URL(url,'http://fixture').searchParams;
    const path=params.get('path')||'';
    customRequests.push([params.get('source'),path,params.get('refresh')]);
    assert.ok(Object.hasOwn(customTree,path),'unexpected folder: '+path);
    return Promise.resolve({entries:customTree[path]});
  };
  const custom=setup(customCatalogue,customStorage);
  custom.store.setOrganizationAvailable(true,true);
  custom.store.open();await flush();
  const pick=async(id,label)=>{
    const node=custom.buttons(custom.ids[id]).find(button=>button.textContent===label);
    assert.ok(node,label);node.fire();await flush();
  };
  assert.ok(!customRequests.some(([,path])=>path.includes('custom/')));
  custom.ids['is-search'].value='v4.0.10';custom.ids['is-search'].fire('input');
  await pick('is-channel','定制');
  assert.deepEqual(customRequests.filter(([,path])=>path.includes('custom/')),[['internal','k3/custom/',null]]);
  const customList=()=>custom.ids['is-list'].textContent;
  for(const name of ['boards/','Bianbu-K3-Desktop.zip','openEuler-K3.tar.gz','factory.zip'])assert.ok(customList().includes(name));
  assert.ok(!customList().includes('unsupported.img'));
  await pick('is-os','openEuler');
  assert.ok(customList().includes('openEuler-K3')&&!customList().includes('factory.zip'));
  await pick('is-os','全部系统');
  custom.ids['is-search'].value='boards';custom.ids['is-search'].fire('input');
  assert.ok(!customList().includes('factory.zip'));
  await pick('is-list','boards/');
  assert.ok(!customRequests.some(([,path])=>path.endsWith('/sample/')));
  await pick('is-list','sample/');
  await pick('is-os','Ubuntu');
  assert.ok(customList().includes('Ubuntu-K3')&&!customList().includes('Demo-K3'));
  custom.ids['is-close'].fire();
  customRequests.length=0;
  const restored=setup(customCatalogue,customStorage);
  restored.store.setOrganizationAvailable(true,true);
  let customChoice;
  restored.store.open(item=>{customChoice=item;},{streamURL:()=>true,chip:'k3'});await flush();
  assert.deepEqual(customRequests.map(([,path])=>path),['','k3/','k3/custom/','k3/custom/boards/','k3/custom/boards/sample/']);
  assert.ok(!restored.ids['is-list'].textContent.includes('Demo-K3'));
  restored.buttons().find(button=>button.textContent==='填入 URL').fire();
  assert.equal(customChoice.url,pkg('Ubuntu-K3.tar.gz').url);
  custom.store.open();await flush();
  const parent=custom.ids['is-path'].children[0].children.find(node=>node.tagName==='select');
  parent.value='';parent.fire('change');await flush();
  assert.ok(customList().includes('factory.zip'));
  await pick('is-list','boards/');
  assert.ok(customList().includes('sample/')&&!customList().includes('Ubuntu-K3'));
  custom.ids['is-search'].value='sample';custom.ids['is-search'].fire('input');
  custom.ids['is-platform'].value='k1';custom.ids['is-platform'].fire('change');await flush();
  assert.ok(customList().includes('Bianbu-K1-custom.zip'));
  custom.ids['is-refresh'].fire();await flush();
  assert.deepEqual(customRequests.at(-1),['internal','k1/custom/','1']);
  custom.ids['is-platform'].value='k3';custom.ids['is-platform'].fire('change');await flush();
  custom.ids['is-search'].value='factory';custom.ids['is-search'].fire('input');
  await custom.source('public');
  assert.ok(customList().includes('v4.0.10'));
  assert.ok(!custom.ids['is-channel'].textContent.includes('定制'));
  assert.ok(!customRequests.some(([source,path])=>source==='public'&&path.includes('custom/')));
  let finishCustom;
  const stalled=setup(url=>url.includes('custom%2F')
    ? new Promise(resolve=>{finishCustom=resolve;}) : customCatalogue(url));
  stalled.store.setOrganizationAvailable(true,true);
  stalled.store.open();await flush();
  stalled.buttons(stalled.ids['is-channel']).find(button=>button.textContent==='定制').fire();await flush();
  await stalled.source('public');
  finishCustom({entries:[pkg('stale.zip')]});await flush();
  assert.ok(stalled.ids['is-list'].textContent.includes('v4.0.10'));
  assert.ok(!stalled.ids['is-list'].textContent.includes('stale.zip'));

  let lateVersion;
  const late=setup(url=>{
    if(url==='/api/image-library?group=fastboot-sequences')return Promise.resolve({artifacts:[{id:'safe',name:'current.itb',size:1}],tasks:[]});
    const target=new URL(url,'http://fixture');const path=target.searchParams.get('path')||'';
    if(path==='k3/version/bianbu/v4.0.10/')return new Promise(resolve=>{lateVersion=resolve;});
    return Promise.resolve({entries:tree[path]});
  });
  late.store.open();for(let n=0;n<20&&!lateVersion;n++)await flush();assert.ok(lateVersion);
  await late.source('local');lateVersion({entries:[pkg('obsolete.tar.gz')]});await flush();
  assert.ok(late.ids['is-list'].textContent.includes('current.itb'));
  assert.ok(!late.ids['is-list'].textContent.includes('obsolete'));
  const cached=setup(()=>Promise.resolve({artifacts:[{id:'unsupported',name:'old.img',size:1}],tasks:[]}));
  cached.store.open(()=>{}, {source:'local'});await flush();
  assert.equal(cached.buttons().find(n=>n.textContent==='使用').disabled,true);
  assert.equal(cached.buttons().find(n=>n.textContent==='删除').disabled,false);
  console.log('Image-store tests passed: configured catalogs, filtering, direct use, source entry, stale dialogs, changed targets, latest selection and existing task safety.');
})().catch(error=>{console.error(error);process.exitCode=1;});
