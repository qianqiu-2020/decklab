'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const cache = [
  {id:'cached-k1-fixture',name:'Debian-13-GNOME-K1-v1.zip',size:65536,state:'ready'},
  {id:'cached-k3-fixture',name:'Debian-13-GNOME-K3-v1.zip',size:65536,state:'ready'},
];

function fixture() {
  const targets = ['a','b'].map((suffix,index) => ({target_id:'usb-'+suffix,target_generation:'attachment-'+suffix,
    label:'Fixture '+suffix,chip:'k3',mode:'loader',present:true,usb:{port_path:[1,index+2]},stream_flash_extended:true}));
  const downloads=[], downloadPolls=[], probes=[], storageReads=[], directories=[], workspaceImports=[], uploads=[], tasks=new Map();
  let nextProbe=null, holdDownload=false, storagePolls=0, finishUploadCleanup;
  function serve(req,res,url,json) {
    const route=url.pathname;
    if (req.method==='GET') {
      if (route==='/api/flash-discover') json({available:true,targets});
      else if (route==='/api/tasks') json({tasks:[]});
      else if (route==='/api/flash-events') json({events:[],next_after:0});
      else if (route==='/api/image-library') json({tasks:[],artifacts:cache});
      else if (route==='/api/image-catalog') json({entries:[]});
      else if (route==='/api/task') {
        const task=tasks.get(url.searchParams.get('id'));
        if (!task) {res.statusCode=404;json({error:'Unknown fixture task'});}
        else {
          if (task.kind==='nor-backup' && task.state==='running') task.progress.done=++storagePolls;
          if (task.kind==='image-download') downloadPolls.push(task.id);
          json({task});
        }
      } else return false;
      return true;
    }
    if (req.method!=='POST' || !['/api/flash-target','/api/image-download','/api/task-start','/api/image-workspace',
      '/api/artifact-create','/api/artifact-append','/api/artifact-delete','/api/artifact-seal'].includes(route)) return false;
    let raw='';
    req.on('data',chunk=>{raw+=chunk;});
    req.on('end',()=>{
      const body=JSON.parse(raw);
      if (route==='/api/image-workspace') {
        if (body.action==='directories') {
          directories.push(body);
          return json({directory:'/fixtures/images',directories:[],archives:[],files:[]});
        }
        workspaceImports.push(body);
        if (body.action==='import-archive') {
          const artifact={...cache[1],name:'original-system.zip'};
          tasks.set('controller-import', {id:'controller-import', request_id:body.request_id,
            kind:'image-prepare', state:'completed', result:{artifact}});
          res.statusCode=502;
          return json({error:'Imported archive reply was lost'});
        }
        const original=workspaceImports[0];
        if (body.action==='import-status' && body.archive_only===true && body.path===original.path
            && body.request_id===original.request_id) return json({task:tasks.get('controller-import')});
        res.statusCode=400;
        return json({error:'Unexpected controller archive request'});
      }
      const target=targets.find(t=>t.target_id===body.target_id && t.target_generation===body.target_generation);
      if (!target) {res.statusCode=409;json({error:'Expected a scoped fixture attachment'});return;}
      if (route.startsWith('/api/artifact-')) {
        uploads.push({route, id:body.id, name:body.name, size:body.size, offset:body.offset, generation:body.target_generation});
        if (route==='/api/artifact-create') return json({artifact:{id:'fixture-partial-upload'}});
        if (body.id!=='fixture-partial-upload') {res.statusCode=409;return json({error:'Unexpected fixture artifact'});}
        if (route==='/api/artifact-delete') {finishUploadCleanup=()=>json({ok:true}); return;}
        if (route==='/api/artifact-append') {
          if (body.offset===0) json({artifact:{received:Buffer.from(body.data_b64,'base64').length}});
          // The second request stays in flight until the browser aborts it.
          return;
        }
        res.statusCode=409;
        return json({error:'The paused upload must not be sealed'});
      }
      const supports=target===targets[1];
      if (route==='/api/flash-target') {
        probes.push(body);
        const reply=()=>json({target,capabilities:{supported:true,chip:'k3',binding_revision:7,can_upload:true,
          target_id:target.target_id,target_generation:target.target_generation,modes:['full','partitions'],artifacts:cache,storages:[],
          ram_boot_supported:true,stream_flash_supported:true,stream_flash_extended:true,
          nor_workspace_supported:supports,storage_inventory_supported:supports,readback_supported:supports,reset_after_supported:supports}});
        if (nextProbe?.id===target.target_id) {nextProbe.release=reply;nextProbe=null;}
        else reply();
        return;
      }
      if (route==='/api/image-download') {
        downloads.push(body);
        const id='download-'+downloads.length;
        const artifact={id:String(downloads.length).repeat(24),name:new URL(body.url).pathname.split('/').pop(),
          state:'ready',sha256:body.sha256 || '0'.repeat(64),size:65536};
        tasks.set(id,{id,kind:'image-download',state:holdDownload?'running':'completed',result:{artifact}});
        holdDownload=false;
        json({task:{id,kind:'image-download',state:'running'}});
        return;
      }
      if (body.kind!=='nor-backup' || !body.temporary_snapshot || !body.read_system || !supports) {
        res.statusCode=400;json({error:'Only simulated storage inventory is allowed'});return;
      }
      storageReads.push(body);
      const job={id:'read-fixture-storage',kind:'nor-backup',state:'running',request_id:body.request_id,
        flash:{operation:'nor-workspace',target_id:target.target_id,target_generation:target.target_generation,write_result:'not-started'},
        progress:{phase:'reading-system-metadata',done:0,total:100}};
      tasks.set(job.id,job);json({task:job});
    });
    return true;
  }
  return {serve,targets,downloads,downloadPolls,probes,storageReads,directories,workspaceImports,uploads,finishUploadCleanup() {finishUploadCleanup();},
    get storagePolls(){return storagePolls;},
    hold(id) {nextProbe={id};return nextProbe;},
    holdNextDownload() {holdDownload=true;},
    finishDownload(id) {tasks.get(id).state='completed';},
    finishRead() {tasks.get('read-fixture-storage').state='completed';}
  };
}

async function run({evaluate,rpc,out,mock,posts}) {
  const browser=(await rpc('Browser.getVersion')).product, frames=[];
  const el=id=>'document.getElementById('+JSON.stringify(id)+')';
  const click=id=>evaluate(el(id)+'.click()');
  const waitPaint=()=>evaluate('new Promise(done=>requestAnimationFrame(()=>requestAnimationFrame(()=>done(true))))');
  const options=()=>evaluate(`(() => {
    const $=id=>document.getElementById(id);
    return {flow:$('flash-dialog').dataset.flow,target:$('fl-device').value,verify:$('fl-verify').value,
      required:$('fl-verify').querySelector('[value=required]').disabled,reset:$('fl-reset-after').checked,
      resetDisabled:$('fl-reset-after').disabled,url:$('fl-url').value,sha:$('fl-url-sha256').value,
      multiple:$('fl-files').multiple,accept:$('fl-files').accept,status:$('fl-status').textContent};
  })()`);
  const persist=extra=>fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify({browser,frames,probes:mock.probes,
    downloads:mock.downloads,downloadPolls:mock.downloadPolls,directories:mock.directories,storageReads:mock.storageReads,storagePolls:mock.storagePolls,
    uploads:mock.uploads,otherPosts:posts,...extra},null,2)+'\n');
  async function until(fn,label) {
    for(let n=0;n<130;n++) {if(await fn()) return; await new Promise(resolve=>setTimeout(resolve,55));}
    const state=await options();persist({failed:label,state});throw new Error(label+' '+JSON.stringify(state));
  }
  const wait=(condition,label)=>until(()=>evaluate(condition),label||condition);
  async function frame(name) {
    const {data}=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,name+'.png'),Buffer.from(data,'base64'));
    frames.push({name,...await options()});persist({});
  }
  const change=(id,value)=>evaluate(`{const x=${el(id)};x.value=${JSON.stringify(value)};x.dispatchEvent(new Event('change',{bubbles:true}));}`);
  async function open(flow) {
    if (await evaluate("!!document.getElementById('b-home-flash-menu')")) await click('b-home-flash-menu');
    await click({normal:'b-flash-discover',fast:'b-fast-flash',ram:'b-ram-boot'}[flow]);
    await wait(el('flash-dialog')+'.dataset.flow==='+JSON.stringify(flow)+' && '+el('fl-device')+'.options.length===3 && !'+el('fl-device')+'.disabled');
  }
  async function choose(target,hold=false) {
    const n=mock.probes.length;
    await change('fl-device',target.target_id);
    await until(()=>mock.probes.length>n && mock.probes.at(-1).target_generation===target.target_generation,'probe selected attachment');
    if (!hold) await wait('!'+el('fl-device')+'.disabled && '+el('fl-device')+'.value==='+JSON.stringify(target.target_id));
  }
  async function toggleMore() {
    if (!await evaluate(el('fl-other-sources')+'.open')) await evaluate(el('fl-other-sources')+".querySelector('summary').click()");
  }
  async function showURL() {
    await toggleMore();
    if (await evaluate(el('fl-url-panel')+'.hidden')) {
      await click('fl-url-toggle');
      await wait('!'+el('fl-url-panel')+'.hidden && document.activeElement==='+el('fl-url'),'URL toggle transfers focus');
    }
  }
  async function cachedImage(image) {
    await click('fl-cache');
    const name = JSON.stringify(image.name);
    const use = `[...document.querySelectorAll('#is-list .is-row')]
      .find(row=>row.querySelector('strong')?.textContent===${name})?.querySelector('button')`;
    await wait('(' + use + ')?.textContent === "使用"', 'choose the downloaded image ' + image.id);
    await evaluate('(' + use + ').click()');
    await wait(el('fl-source-summary') + '.textContent.includes(' + name + ')', 'bound image source');
    assert.equal(await evaluate(el('fl-artifact') + '.value'), image.id);
  }
  async function filePicker(multiple,accept) {
    const v=await options();assert.equal(v.multiple,multiple);assert.equal(v.accept,accept);
    await evaluate(`window.__fileInputClicks=0;${el('fl-files')}.addEventListener('click',e=>{
      ++window.__fileInputClicks;e.preventDefault();
    },{once:true});${el('fl-local')}.click();`);
    assert.equal(await evaluate('window.__fileInputClicks'),1,'upload button opens its native file control exactly once');
  }
  async function replace(id,value) {
    await evaluate(el(id)+'.focus();'+el(id)+'.select()');
    await rpc('Input.insertText',{text:value});
  }
  const [oldBoard,nextBoard]=mock.targets;
  await open('normal');await choose(oldBoard);
  assert.deepEqual(await evaluate(`Object.fromEntries(Object.entries({
    'fl-source-menu':'fl-files','fl-source-selection':'fl-source-summary','fl-mode-field':'fl-mode',
    'fl-board-details':'fl-board-name','fl-discover-slot':'fl-discover','fl-read-nor-slot':'fl-read-nor',
  }).map(([slot, id]) => [slot, document.getElementById(slot)?.contains(document.getElementById(id))
    && document.querySelectorAll('#' + id).length === 1]))`), {
    'fl-source-menu':true, 'fl-source-selection':true, 'fl-mode-field':true,
    'fl-board-details':true, 'fl-discover-slot':true, 'fl-read-nor-slot':true,
  });
  await filePicker(true,'');
  for (const [button,source] of [['fl-store',null],['fl-cache','local']]) {
    await click(button);await wait(el('image-store-dialog')+'.open');
    if (source) assert.equal(await evaluate(el('is-source')+'.value'),source);
    await click('is-close');
  }
  await evaluate(`window.cachedSelect=${el('fl-artifact')};window.cachedOption=${el('fl-artifact')}.options[1];`);
  await cachedImage(cache[0]);
  assert.ok(await evaluate('!' + el('fl-chip-warning') + '.hidden && ' + el('fl-plan') + '.disabled'));
  assert.match(await evaluate(el('fl-chip-warning') + '.textContent'), /K3.*Debian-13-GNOME-K1/);
  await frame('00-incompatible-image');
  await cachedImage(cache[1]);
  assert.ok(await evaluate(el('fl-chip-warning') + '.hidden && !' + el('fl-plan') + '.disabled'));
  assert.deepEqual(await evaluate(`[window.cachedSelect===${el('fl-artifact')},window.cachedOption.isConnected,
    ${el('fl-workspace')}.hidden,${el('fl-workspace')}.disabled]`), [true,true,false,false]);
  const mode = el('fl-mode');
  await evaluate(`window.cachedMode=${mode};window.cachedMode.focus();`);
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'End',code:'End',windowsVirtualKeyCode:35});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'End',code:'End',windowsVirtualKeyCode:35});
  await wait(mode+'.value==="partitions"','switch the write mode from the keyboard');
  assert.ok(await evaluate(`window.cachedMode===${mode} && document.activeElement===${mode}`));
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Home',code:'Home',windowsVirtualKeyCode:36});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Home',code:'Home',windowsVirtualKeyCode:36});
  await wait(mode+'.value==="full"','return to whole-image mode');

  const uploadFile=path.resolve(out,'paused-upload-fixture.bin');
  fs.writeFileSync(uploadFile,Buffer.alloc(2*1024**2,0x3f));
  const {root}=await rpc('DOM.getDocument');
  const {nodeId}=await rpc('DOM.querySelector',{nodeId:root.nodeId,selector:'#fl-files'});
  await rpc('DOM.setFileInputFiles',{nodeId,files:[uploadFile]});
  await until(()=>mock.uploads.length===3,'hold the second chunk after 1 MiB is received');
  await wait('!'+el('fl-image-transfer')+'.hidden && '+el('fl-image-transfer-text')+'.textContent.includes("50%")',
    'show progress while uploading');
  assert.equal(await evaluate(el('fl-image-transfer-progress')+'.value'),1024**2);
  await click('fl-upload-cancel');
  await until(()=>mock.uploads.length===4,'clean up only the incomplete artifact after abort');
  assert.equal(await evaluate(el('fl-upload-cancel')+'.disabled'),true);
  assert.match(await evaluate(el('fl-image-transfer-text')+'.textContent'),/正在取消上传/);
  await click('fl-upload-cancel');
  assert.deepEqual(mock.uploads.map(request=>request.route),
    ['/api/artifact-create','/api/artifact-append','/api/artifact-append','/api/artifact-delete']);
  assert.equal(mock.uploads.at(-1).id,'fixture-partial-upload');
  assert.ok(mock.uploads.every(request=>request.generation===oldBoard.target_generation));
  mock.finishUploadCleanup();
  await wait(el('fl-image-transfer')+'.hidden && '+el('fl-status')+'.textContent.includes("已取消上传")','archive cancellation result');
  assert.equal(await evaluate(el('fl-artifact')+'.value'),cache[1].id);
  await click('fl-source-clear');
  assert.deepEqual(await evaluate(`[${el('fl-artifact')}.value,${el('fl-workspace')}.hidden,${el('fl-plan')}.disabled]`), ['',true,true]);
  await toggleMore();await click('fl-directory');
  await wait(el('image-workspace-dialog')+'.open');
  await until(()=>mock.directories.length===1,'opening control-host import reads the directory listing');
  await click('iw-close');
  await showURL();
  await frame('01-normal-image-sources');
  await evaluate(el('fl-url-sha256')+".closest('details').querySelector('summary').click()");
  const sha='B'.repeat(64);
  for (const action of ['enter','change','paste']) {
    const url='https://images.example.test/'+action+'.img', count=mock.downloads.length;
    if (action==='enter') await replace('fl-url-sha256',sha);
    if (action==='paste') {
      await evaluate(el('fl-url-sha256')+".focus();"+el('fl-url-sha256')+".select()");
      await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Backspace',code:'Backspace',windowsVirtualKeyCode:8});
      await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Backspace',code:'Backspace',windowsVirtualKeyCode:8});
      await evaluate(`{const clip=new DataTransfer();clip.setData('text/plain',${JSON.stringify(url)});
        ${el('fl-url')}.dispatchEvent(new ClipboardEvent('paste',{clipboardData:clip,bubbles:true,cancelable:true}));}`);
    } else {
      await replace('fl-url',url);
      if (action==='enter') {
        await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
        await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
      } else await evaluate(el('fl-url-sha256')+'.focus()');
    }
    await until(()=>mock.downloads.length===count+1,action+' submits its URL');
    await wait(el('fl-source-summary')+'.textContent.includes('+JSON.stringify(action+'.img')+')','ready '+action+' artifact');
    await evaluate(el('fl-url')+".dispatchEvent(new Event('change',{bubbles:true}))");
    await waitPaint();
    assert.equal(mock.downloads.length,count+1,action+' followed by a change cannot duplicate the completed request');
    assert.deepEqual([mock.downloads[count].url,mock.downloads[count].sha256,mock.downloads[count].target_generation],
      [url,action==='paste'?'':sha.toLowerCase(),oldBoard.target_generation]);
    if (action==='enter') await frame('02-url-and-checksum');
  }
  assert.equal(new Set(mock.downloads.map(d=>d.request_id)).size,3);

  mock.holdNextDownload();
  const restoredTask = 'download-4', storageKey = 'decklab-image-download:' + oldBoard.target_id;
  const originalPolls = () => mock.downloadPolls.filter(id=>id===restoredTask).length;
  await change('fl-url','https://images.example.test/recovered.img');
  await until(()=>originalPolls()>0,'observe the running download before reload');
  assert.equal(await evaluate('sessionStorage.getItem('+JSON.stringify(storageKey)+')'),restoredTask);
  await evaluate('window.beforeDownloadReload=true');
  await rpc('Page.reload',{ignoreCache:true});
  await wait("!window.beforeDownloadReload && document.querySelectorAll('.dev').length > 0",'reload the workbench');
  const pollsBeforeRestore = originalPolls();
  await open('normal');await choose(oldBoard,true);
  await until(()=>originalPolls()>=pollsBeforeRestore+2,'restore and poll the original download');
  assert.equal(mock.downloads.length,4,'reload does not submit a second download');
  assert.equal(await evaluate(el('fl-download-cancel')+'.hidden'),false);
  mock.finishDownload(restoredTask);
  await wait(el('fl-source-summary')+'.textContent.includes("recovered.img")','use the completed download after reload');
  assert.equal(await evaluate('sessionStorage.getItem('+JSON.stringify(storageKey)+')'),null);
  await frame('download-resumed-after-reload');

  await choose(nextBoard);
  await change('fl-verify','if-supported');
  if (!await evaluate(el('fl-reset-after')+'.checked')) await click('fl-reset-after');
  await wait('!'+el('fl-read-nor')+'.disabled');
  await evaluate(`window.readPanel=${el('fl-storage-details')};window.readAction=${el('fl-read-nor')};
    window.readAction.focus();`);
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r'});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
  await click('fl-read-nor');
  await until(()=>mock.storageReads.length===1,'begin the simulated read');
  await wait('!'+el('fl-url')+'.disabled');
  await showURL();
  await replace('fl-url','https://');
  if (!await evaluate(el('fl-url-sha256')+".closest('details').open"))
    await evaluate(el('fl-url-sha256')+".closest('details').querySelector('summary').click()");
  await replace('fl-url-sha256','abcde');
  await evaluate(`window.__inputReferences=['fl-url','fl-url-sha256','fl-files','fl-other-sources','fl-verify','fl-reset-after'].map(id=>[id,document.getElementById(id)]);
    ${el('fl-url-sha256')}.focus();${el('fl-url-sha256')}.setSelectionRange(1,4);`);
  const startPolls=mock.storagePolls;
  await until(()=>mock.storagePolls>=startPolls+2,'two original storage task responses');
  await waitPaint();
  assert.equal(mock.storageReads.length,1,'one original read is shared by the repeated input');
  assert.ok(await evaluate(`window.readPanel===${el('fl-storage-details')} && window.readAction===${el('fl-read-nor')}`));
  assert.deepEqual(await evaluate(`[window.__inputReferences.every(([id,node])=>node===document.getElementById(id)),
    document.activeElement===${el('fl-url-sha256')},${el('fl-url-sha256')}.selectionStart,${el('fl-url-sha256')}.selectionEnd,
    ${el('fl-url-sha256')}.value,${el('fl-url')}.value,${el('fl-other-sources')}.open]`),[true,true,1,4,'abcde','https://',true]);
  await frame('03-editing-during-storage-polls');
  mock.finishRead();
  await wait(el('flash-dialog')+'.dataset.taskState==="completed"','last storage receipt');
  await click('fl-close');
  await open('ram');await choose(oldBoard);
  await filePicker(false,'.tar.gz,.tgz,.tar,.zip');
  assert.equal(await evaluate(el('fl-confirm-options')+'.hidden'),true);
  await showURL();
  assert.equal((await options()).url,'');
  await frame('04-ram-sources');
  await toggleMore();await click('fl-directory');
  await wait(el('image-workspace-dialog')+'.open');
  await until(()=>mock.directories.length===2,'locate the original archive on the controller');
  assert.ok(await evaluate(el('iw-import-hint')+'.textContent.includes("内存启动直接读取原始镜像包")'));
  await replace('iw-directory','/fixtures/images/original-system.zip');
  await click('iw-import');
  await wait('!'+el('image-workspace-dialog')+'.open','recover the original controller import');
  assert.deepEqual(mock.workspaceImports.map(item=>item.action), ['import-archive','import-status']);
  assert.equal(mock.workspaceImports[1].archive_only,true);
  assert.equal(mock.workspaceImports[1].request_id,mock.workspaceImports[0].request_id);
  await wait(el('fl-source-summary')+'.textContent.includes("original-system.zip")','mount the recovered archive');

  // Leave the first board's capabilities pending, then reopen a different flow and select the other board.
  await choose(nextBoard);
  const gate=mock.hold(oldBoard.target_id);
  await choose(oldBoard,true);await until(()=>!!gate.release,'delay old capability response');
  await click('fl-close');await open('fast');await choose(nextBoard);
  const streamURL='https://images.example.test/current-system.zip';
  await replace('fl-fast-url',streamURL);
  await click('fl-fast-nor'); await click('fl-fast-verify-archive');
  await evaluate(`window.__fastInputs=['fl-fast-url','fl-fast-nor','fl-fast-system','fl-fast-verify-archive','fl-reset-after']
    .map(id=>[id,document.getElementById(id)])`);
  const before=await options();assert.equal(before.reset,true);assert.equal(before.resetDisabled,false);
  const responses=()=>evaluate("performance.getEntriesByType('resource').filter(e=>new URL(e.name).pathname==='/api/flash-target').length");
  const previous=await responses();
  gate.release();await until(async()=>await responses()>previous,'receive stale capability response');await waitPaint();
  const after=await options();
  assert.equal(after.target,nextBoard.target_id);assert.equal(after.verify,'if-supported');
  assert.equal(after.required,false);assert.equal(after.resetDisabled,false);assert.equal(after.reset,true);
  assert.deepEqual(await evaluate(`[window.__fastInputs.every(([id,node])=>node===document.getElementById(id)),
    ${el('fl-fast-url')}.value,${el('fl-fast-system')}.checked,${el('fl-fast-nor')}.checked,${el('fl-fast-verify-archive')}.checked]`),
    [true,streamURL,true,true,true]);
  await frame('05-fast-options-after-old-receipt');
  assert.deepEqual(posts,[]);
  persist({passed:true,keyboardMode:true,partialUploadCancelled:true,resumedDownload:restoredTask});
  console.log('Image binding, keyboard write mode, upload cancellation, scoped downloads, reload recovery and preserved drafts passed.');
}
module.exports={fixture,run};
