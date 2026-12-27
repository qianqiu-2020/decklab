'use strict';
// Entirely local HTTP fixtures. No real device, station, or image download.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

function fixture() {
  const target = {target_id:'f'.repeat(24), target_generation:'a'.repeat(24), serial:'', present:true,
    mode:'bootrom', chip:'k3', usb:{port_path:[1,4]}, usb_link_speed:3,
    eeprom_identity_supported:true, eeprom_identity_write_supported:false};
  const media = [
    {id:'mmc:0', kind:'sd', media_id:'4'.repeat(64), size:16 * 1024**3},
    {id:'usb:0', kind:'usb', media_id:'6'.repeat(64), size:32 * 1024**3, usb_hint:'1209:7abc/9Ab1'},
    {id:'usb:1', kind:'usb', media_id:'8'.repeat(64), size:32 * 1024**3, usb_hint:'1209:7abc/a4Bc'},
  ].map(disk => ({...disk, sector_size:512, capacity_verified:true}));
  const calls = [], previewFailures = [], artifacts = [], tasks = new Map();
  let listing, plan;
  function caps() {
    return {...target, supported:!!target.serial, can_upload:!!target.serial, modes:['full','partitions'],
      board_serial:target.serial, binding_revision:1, storage_inventory_only:true, storage_inventory_supported:true,
      readback_supported:true, storages:[], artifacts, image_preparation_supported:true,
      removable_media_kinds:['sd','usb'], removable_media_supported:!!target.serial, removable_media:listing,
      reason:!target.serial?'board-identity-read-required':undefined};
  }
  function makeArtifact(name, size) {
    const file = {id:String(artifacts.length + 1).repeat(24), name, size, state:'ready', sha256:'5'.repeat(64)};
    artifacts.push(file);
    return {artifact:file, preparation_task:{id:'prepare-'+file.id,state:'completed',kind:'image-prepare',
      result:{artifact:file,preparation:{chip_families:['k3']}}}};
  }
  function serve(req, res, url, json) {
    const route = url.pathname;
    if (req.method === 'GET') {
      if (route === '/api/devices') json({devices:[]});
      else if (route === '/api/flash-discover') json({available:true,targets:[target]});
      else if (route === '/api/tasks') json({tasks:[]});
      else if (route === '/api/flash-capabilities') json(caps());
      else if (route === '/api/image-library') json({artifacts,tasks:[]});
      else if (route === '/api/flash-events') json({events:[],next_after:0});
      else if (route === '/api/task') {
        const task=tasks.get(url.searchParams.get('id'));
        if (task) json({task});
        else {res.statusCode=404;json({error:'No fixture task'});}
      } else return false;
      return true;
    }
    if (req.method!=='POST' || !['/api/flash-target','/api/flash-plan','/api/task-start','/api/artifact-create',
      '/api/artifact-append','/api/artifact-seal','/api/image-download','/api/image-prepare'].includes(route)) return false;
    let raw='';
    req.on('data',chunk=>{raw+=chunk;});
    req.on('end',()=>{
      const body=JSON.parse(raw);
      calls.push({route,body});
      const task={id:calls.length.toString(16).padStart(24,'0'),state:'completed',actor:'web',request_id:body.request_id};
      tasks.set(task.id,task);
      if (route==='/api/flash-target') {
        if (body.action==='eeprom-read') {
          const before=target.target_generation;
          Object.assign(target,{serial:'DEMO-260',target_generation:'b'.repeat(24),mode:'loader',usb_link_speed:4,usb:{port_path:[2,4]}});
          task.result={...target,operation:'eeprom-read',mac:'02:01:02:03:04:05',previous_usb_endpoint:'1.4',
            previous_target_generation:before};
          json({task});
        } else json({target,capabilities:caps()});
      } else if (route==='/api/artifact-create') json({artifact:{id:'1'.repeat(24)}});
      else if (route==='/api/artifact-append') json({artifact:{received:body.offset+Buffer.from(body.data_b64,'base64').length}});
      else if (route==='/api/artifact-seal') json(makeArtifact('Demo-K3.zip',32));
      else if (route==='/api/image-download') {
        task.kind='image-download';task.result=makeArtifact('Demo-K3.img.gz',1024);
        json({task});
      } else if (route==='/api/image-prepare') json({task:{...task,kind:'image-prepare',result:{preparation:{chip_families:['k3']}}}});
      else if (route==='/api/flash-plan' && body.mode==='full') {
        if (previewFailures.length) {
          Object.assign(task,{kind:'flash-preview',state:'failed',...previewFailures.shift()});
          return json({task});
        }
        plan={...body,id:'3'.repeat(24),ready:true,write_layout:true,image_type:'package',target_storage:'mmc:2',
          board_serial:target.serial,artifact:artifacts.find(a=>a.id===body.artifact_id),total_bytes:1024**3,
          writes:[{storage:'mmc:2',partition:'rootfs',offset:1024**2,size:1024**3,write_sha256:'8'.repeat(64)}]};
        json({plan});
      }
      else if (route==='/api/flash-plan') {
        const disk=media.find(d=>body.media_id===d.media_id);
        if (!disk) {res.statusCode=400;json({error:'Missing medium'});return;}
        plan={...body,id:'d'.repeat(24),image_type:'card',ready:true,write_layout:true,media:disk,physical_storage:disk.id,
          board_serial:target.serial,artifact:artifacts.find(a=>a.id===body.artifact_id),total_bytes:1024**3,
          writes:[{storage:disk.id,target:disk.id,partition:'bootfs',offset:1024**2,size:1024**3,write_size:1024**3,write_sha256:'8'.repeat(64)}]};
        json({plan});
      } else if (body.removable) {
        target.target_generation='c'.repeat(24);
        listing={read_only:true, full_backup:false, removable:true, media, target_generation:target.target_generation,
          board_serial:target.serial};
        task.kind='flash';
        task.flash={operation:'storage-inventory',removable:true,storage_inventory_only:true,request_serial:target.serial,
          target_id:target.target_id,write_result:'not-started',storage_inventory:listing};
        task.result={storage_inventory:listing,target_generation:target.target_generation};
        json({task});
      } else if (body.kind==='flash' && plan && body.plan_id===plan.id) {
        task.kind='flash';
        task.flash={operation:'flash',plan,target_id:target.target_id,request_serial:target.serial,
          target_generation:target.target_generation,write_result:'completed'};
        const verified_bytes=plan.verify==='none'?0:plan.total_bytes;
        task.result={plan_id:plan.id,written_bytes:plan.total_bytes,verified_bytes,
          write_result:'completed',verify_result:verified_bytes?'verified':'not-requested',boot_result:'not-requested',media_result:{
          mode:plan.mode,media:plan.media,board_serial:target.serial,target_generation:target.target_generation,
          written_bytes:plan.total_bytes,verified_bytes,artifact_sha256:plan.artifact.sha256}};
        if (plan.mode==='full') delete task.result.media_result;
        json({task});
      } else {res.statusCode=400;json({error:'Unexpected action'});}
    });
    return true;
  }
  return {target, calls, serve, previewFailures};
}

async function run({evaluate,rpc,out,mock,posts,usbBoard}) {
  const el=id=>'document.getElementById('+JSON.stringify(id)+')';
  const visible=id=>el(id)+'?.checkVisibility()';
  const click=id=>evaluate(el(id)+'.click()');
  async function language(code, expected) {
    await evaluate('{const s='+el('language-select')+';s.value='+JSON.stringify(code)+';s.dispatchEvent(new Event("change",{bubbles:true}));}');
    await wait(el('flash-dialog')+'.innerText.includes('+JSON.stringify(expected)+')');
  }
  const resize=(width,height)=>rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:width<600});
  const pause=ms=>new Promise(resolve=>setTimeout(resolve,ms));
  async function shot(name) {
    await pause(130);
    const png=await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(out,'media-'+name+'.png'),Buffer.from(png.data,'base64'));
  }
  async function wait(test) {
    for(let i=0;i<100;i++){if(await evaluate(test)) return;await pause(40);}
    await shot('problem');
    assert.fail(test+' '+JSON.stringify(mock.calls.map(c=>c.route))+' '+(await evaluate('document.body.innerText.slice(-410)')));
  }
  await resize(1330,820);
  await wait(visible('b-usb-direct-flash'));
  assert.equal(await evaluate('document.querySelectorAll(".dev").length'),0);
  await wait('document.body.innerText.includes("仅接 USB 刷机")');
  await shot('entry');
  await resize(390,844);
  await wait(visible('b-usb-direct-flash'));
  await shot('mobile-entry');
  await resize(1330,820);
  await click('b-usb-direct-flash');
  await wait(visible('fl-device'));
  await pause(160);
  if (!mock.calls.length) await evaluate('{const d='+el('fl-device')+';d.value="'+mock.target.target_id+'";d.dispatchEvent(new Event("change"))}');
  await wait(visible('fl-identity-read')+' && !'+el('fl-identity-read')+'.disabled');
  await shot('identify');
  for (const control of ['fl-sources','fl-plan','fl-write-section','fl-target-storage','fl-verify']) {
    assert.ok(!await evaluate(visible(control)),control);
  }
  if (usbBoard) {
    await resize(390,844);
    await wait(visible('fl-identity-read'));
    assert.match(await evaluate(el('fl-device')+'.selectedOptions[0].textContent'), /^USB 端口 1\.4 · K3/);
    await shot('mobile-identify');
  }
  await click('fl-identity-read');
  await wait(visible('fl-use-production-card'));
  if (usbBoard) {
    await wait(visible('fl-use-board'));
    assert.equal(await evaluate(el('fl-use-board')+'.getAttribute("aria-pressed")'),'true');
    for (const [code, heading] of [['en','Flash board'],['zh-CN','刷写板卡']]) {
      await language(code,heading);
      for (const width of [390,320]) {
        await resize(width,844);
        for (const id of ['fl-stage-body','fl-footer','flash-dialog']) {
          assert.ok(await evaluate(el(id)+'.scrollWidth <= '+el(id)+'.clientWidth + 1'),code+' overflow in '+id+' at '+width);
        }
      }
      await wait(visible('fl-discover'));
      assert.equal(await evaluate(el('fl-verify')+'.value'),'none');
      const labels = await evaluate('[...document.getElementById("fl-verify").options].map(o=>o.text)');
      assert.deepEqual(labels,code==='en' ? ['Off','Verify when supported','Required'] : ['关闭','能力支持时校验','必须通过']);
      assert.equal(await evaluate(el('fl-close')+'.textContent'),code==='en' ? 'Close' : '关闭');
      assert.equal(await evaluate(el('fl-target-storage')+'.options[0].text'),code==='en' ? 'Check in preview' : '预览时核对目标磁盘');
      assert.match(await evaluate(el('fl-board')+'.textContent'),/SN DEMO-260.*2\.4/);
      assert.ok(await evaluate(`(() => {
        const select=document.getElementById('fl-target-storage'), intrinsic=select.cloneNode(true);
        intrinsic.removeAttribute('id');
        intrinsic.style.cssText='position:absolute;visibility:hidden;width:max-content;max-width:none';
        select.after(intrinsic);
        const fits=select.clientWidth>=intrinsic.clientWidth;
        intrinsic.remove();
        return fits;
      })()`),'the selected target disk message must fit at 320 px');
      await shot('options-'+code);
    }
    await resize(1330,820);
    await evaluate('{const d=new DataTransfer();d.items.add(new File([new Uint8Array(32)],"Demo-K3.zip"));const i='+el('fl-files')+
      ';i.files=d.files;i.dispatchEvent(new Event("change",{bubbles:true}));}');
    await wait(visible('fl-plan')+' && !'+el('fl-plan')+'.disabled');
    await shot('board');
    // Each failed preview must keep its diagnostic through a language switch, without retrying or writing.
    await resize(390,844);
    const failures = [
      ['system-disk-selection-required', '无法唯一确定系统盘，请核对 EEPROM 第二级启动介质和已连接的磁盘。',
        'Could not identify a single system disk. Check the secondary boot device in EEPROM and the connected disks.'],
      ['system-disk-unavailable', '所选系统盘不可用，请核对板卡的存储连接和盘号。',
        'The selected system disk is unavailable. Check the storage connection on the board and the disk number.'],
      ['verify-unavailable', '当前加载器或目标存储不支持所需的回读校验。未开始刷写。请换用支持回读的加载器或目标存储后重新预览。',
        'Readback verification is unavailable. No write started. Use a compatible loader or storage device and preview again.'],
      ['capacity-mismatch', '请核对镜像与目标盘的容量和扇区大小。',
        'Check the capacities and sector sizes of the image and the target disk.'],
      ['target-changed', '目标设备或存储布局已变化，请核对板卡和 USB 连接。',
        'The target device or storage layout changed. Check the board and the USB connection.'],
    ];
    const notices = '["fl-status","fl-task-status"].map(id=>document.getElementById(id).textContent)';
    for (const [i,[code,zh,en]] of failures.entries()) {
      const id = i.toString(16).padStart(12,'a');
      mock.previewFailures.push({flash:{error_code:code},error:zh+' flashing executor reported failure（诊断 '+id+'）'});
      await language('en','Flash board');
      await click('fl-plan');
      await wait(el('fl-status')+'.textContent.includes("'+id+'")');
      for (const [locale,heading,label] of [['en','Flash board',en+' (Diagnostic '+id+')'],['zh-CN','刷写板卡',zh+'（诊断 '+id+'）']]) {
        await language(locale,heading);
        await shot('preview-'+code+'-'+locale);
        assert.deepEqual(await evaluate(notices),[label,label]);
        assert.equal(await evaluate(el('fl-start')+'.disabled'),true);
      }
    }
    assert.equal(mock.calls.filter(c=>c.route==='/api/task-start').length,0);
    await resize(1330,820);
    await click('fl-plan');
    await wait(visible('fl-start')+' && !'+el('fl-start')+'.disabled');
    await shot('board-review');
    await click('fl-start');
    await wait(el('fl-results')+'.textContent.includes("未执行")');
    assert.equal(await evaluate(el('fl-results')+'.textContent.includes("校验通过")'),false);
    await shot('board-done');
    const plans=mock.calls.filter(c=>c.route==='/api/flash-plan');
    assert.equal(plans.length,failures.length + 1);
    const payload=plans.at(-1).body;
    assert.equal(payload.mode,'full');
    assert.equal(payload.verify,'none');
    assert.equal(payload.serial,mock.target.serial);
    assert.equal(payload.target_generation,mock.target.target_generation);
    assert.equal(payload.media_id,undefined);
    assert.equal(mock.calls.filter(c=>c.route==='/api/task-start').length,1);
    assert.ok(!posts.includes('/api/session-send'));
    console.log('USB-only board flash from download mode passed.');
    return;
  }
  await click('fl-use-production-card');
  await wait(visible('fl-card-scan'));
  assert.equal(await evaluate(el('fl-files')+'.multiple'),false);
  assert.ok(await evaluate(el('flash-dialog')+'.innerText.includes("首次查找前")'));
  await click('fl-card-scan');
  await wait(visible('fl-card-usb-0'));
  await wait(visible('fl-card-usb-1'));
  assert.match(await evaluate(el('fl-card-usb-0')+'.innerText'),/1209:7abc[^]*9Ab1/);
  assert.match(await evaluate(el('fl-card-usb-1')+'.innerText'),/1209:7abc[^]*a4Bc/);
  assert.ok(await evaluate(el('flash-dialog')+'.innerText.includes("多只 U 盘")'));
  assert.equal(await evaluate(el('fl-plan')+'.disabled'),true);
  await click('fl-card-usb-0');
  await wait(visible('fl-verify'));
  assert.equal(await evaluate(el('fl-verify')+'.value'),'none');
  for (const control of ['fl-target-storage','fl-reset-after','fl-read-nor']) {
    assert.ok(!await evaluate(visible(control)),control);
  }
  await evaluate('{const d=new DataTransfer(); d.items.add(new File([new Uint8Array(32)],"Demo-K3.zip"));const input='+el('fl-files')+';input.files=d.files; input.dispatchEvent(new Event("change",{bubbles:true}));}');
  await wait('!'+el('fl-plan')+'.disabled');
  await shot('selection');
  await click('fl-plan');
  await wait(visible('fl-start')+' && !'+el('fl-start')+'.disabled');
  const warning = el('fl-preview')+'.querySelector(".fl-card-warning")';
  const ordinary = el('fl-preview')+'.querySelector(".fl-risk-summary")';
  assert.ok(await evaluate('getComputedStyle('+warning+').color !== getComputedStyle('+ordinary+').color'),
    'The automatic install warning must stand out from the normal write summary');
  assert.ok(await evaluate(el('fl-preview')+'.innerText.includes("写入量")'));
  assert.ok(await evaluate(el('fl-preview')+'.innerText.includes("写入后不回读校验")'));
  await shot('review');
  await language('en','Booting this media may overwrite the board OS and firmware');
  await wait(el('flash-dialog')+'.innerText.includes("9Ab1")');
  assert.ok(await evaluate(el('fl-preview')+'.innerText.includes("Bytes to write")'));
  await shot('review-en');
  assert.ok(await evaluate(el('flash-dialog')+'.innerText.includes("Board serial DEMO-260")'));
  await language('zh-CN','用它启动可能自动覆盖板内系统和固件');
  assert.ok(await evaluate(el('flash-dialog')+'.innerText.includes("板号 DEMO-260")'));
  await click('fl-edit');
  await wait(visible('fl-use-boot-card'));
  await click('fl-use-board');
  await wait(el('fl-files')+'.multiple');
  assert.ok(!await evaluate(visible('fl-card-scan')));
  assert.ok(!await evaluate(visible('fl-start')));
  await resize(390,844);
  await click('fl-use-boot-card');
  await wait(visible('fl-card-mmc-0'));
  assert.ok(await evaluate(el('fl-plan')+'.disabled'));
  assert.equal(await evaluate(el('fl-files')+'.multiple'),false);
  await click('fl-card-usb-1');
  assert.equal(await evaluate(el('fl-verify')+'.value'),'none');
  await evaluate('{const s='+el('fl-verify')+';s.value="required";s.dispatchEvent(new Event("change",{bubbles:true}));}');
  await wait(el('flash-dialog')+'.innerText.includes("用 U 盘启动需要板载固件支持")');
  await evaluate(el('fl-purpose')+'.scrollIntoView({block:"start"})');
  await shot('mobile-selection');
  await language('en','USB boot requires support');
  await wait(el('fl-card-usb-1')+'.innerText.includes("a4Bc")');
  await shot('mobile-selection-en');
  assert.ok(await evaluate(el('flash-dialog')+'.scrollWidth <= '+el('flash-dialog')+'.clientWidth + 1'));
  await language('zh-CN','用 U 盘启动需要板载固件支持');
  await click('fl-card-mmc-0');
  await wait('!'+el('flash-dialog')+'.innerText.includes("用 U 盘启动需要板载固件支持")');
  await click('fl-url-toggle');
  await wait(visible('fl-url'));
  await evaluate('{const u='+el('fl-url')+';u.value="https://images.example.test/Demo-K3.img.gz";u.dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",bubbles:true}));}');
  await wait(el('fl-source-selection')+'.textContent.includes("Demo-K3.img.gz") && !'+el('fl-plan')+'.disabled');
  assert.ok(await evaluate(el('flash-dialog')+'.scrollWidth <= '+el('flash-dialog')+'.clientWidth + 1'));
  await shot('mobile');
  await language('en','Run the system from removable media');
  await click('fl-plan');
  await wait(visible('fl-start')+' && !'+el('fl-start')+'.disabled');
  await wait(el('flash-dialog')+'.innerText.includes("Board serial DEMO-260")');
  assert.match(await evaluate(el('fl-status')+'.textContent'), /Plan ready/);
  await shot('mobile-review-en');
  await language('zh-CN','用于从外接介质运行系统');
  await wait(el('flash-dialog')+'.innerText.includes("制作启动卡 · SD 卡")');
  assert.match(await evaluate(el('fl-status')+'.textContent'), /计划已准备/);
  await shot('mobile-review');
  await click('fl-start');
  await wait(el('fl-results')+'.textContent.includes("已回读校验")');
  await shot('done');
  await language('en','Run the system from removable media');
  await wait(el('fl-results')+'.innerText.includes("SD card")');
  await shot('mobile-done-en');
  const byRoute=route=>mock.calls.filter(c=>c.route==='/api/'+route).map(c=>c.body);
  const plans=byRoute('flash-plan');
  assert.deepEqual(plans.map(p=>[p.mode,p.target_storage,p.verify]),[['production-card','usb:0','none'],['boot-card','mmc:0','required']]);
  assert.equal(byRoute('flash-target').filter(p=>p.action==='eeprom-read').length,1);
  assert.equal(byRoute('artifact-seal').length,1);
  assert.equal(byRoute('image-download').length,1);
  assert.ok(byRoute('task-start')[0].removable);
  assert.equal(byRoute('task-start').length,2);
  assert.equal(byRoute('task-start')[1].plan_id,'d'.repeat(24));
  assert.ok(plans.every(p=>p.target_generation==='c'.repeat(24) && p.serial==='DEMO-260'));
  assert.ok(!posts.includes('/api/session-send'));
  console.log('USB-only boot and production media browser checks passed.');
}

module.exports={fixture,run};
