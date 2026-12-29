'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const primary = {id:'a'.repeat(24), name:'fixture-os.zip', size:16777216};
const companion = {id:'b'.repeat(24), name:'fixture-firmware.zip', size:1048576};
const revision = {id:'c'.repeat(24), name:'fixture-os-revised.zip', size:16777216};
const sha = digit => digit.repeat(64);
const osLayout = 'partition_universal.json', altLayout = 'partition_usb.json';
const norLayout = 'partition_nor.json', altNor = 'partition_nor_small.json';

function preparation(image) {
  const root = {name:'rootfs', offset:1048576, size:4194304, payload:'rootfs.ext4', sha256:sha('1'), payload_size:3145728};
  const esp = {name:'ESP', offset:65536, size:262144, payload:'esp.vfat', sha256:sha('a'), payload_size:262144};
  const kernel = {name:'bootfs', offset:327680, size:524288, payload:'bootfs.ext4', sha256:sha('b'), payload_size:524288};
  const alt = {...root, name:'data', payload:'data.ext4', sha256:sha('2')};
  const boot = {name:'uboot', offset:131072, size:524288, payload:'u-boot.bin', sha256:sha('3'), payload_size:131072};
  const firmwareOnly = image.id === companion.id, revised = image.id === revision.id;
  const table = (name, format, selected, hash, partitions) => ({name, format, selected, sha256:sha(hash), partitions});
  return {id:'ready-' + image.id, kind:'image-prepare', state:'completed', result:{preparation:{
    layout_version:2, metadata_version:3,
    catalogue:[
      ...(firmwareOnly ? [] : [
        table(osLayout,'gpt',true,revised ? '5' : '4',revised ? [alt] : [esp,kernel,root]),
        table(altLayout,'gpt',false,'5',[alt])
      ]),
      table(norLayout,'mtd',firmwareOnly,firmwareOnly ? '6' : '7',[boot]),
      table(altNor,'mtd',false,'8',[{...boot, name:'rescue', payload:'rescue.bin', sha256:sha('9')}]),
      table('partition_flash.json','mtd',false,'0',[])
    ],
    ...(revised ? {table_choice:{destination:osLayout,name:altLayout,original_id:primary.id}} : {}),
    payload_metadata:[
      {partition:'rootfs',sha256:sha('1'),content:{version:'OS fixture 1.0',filesystem:{type:'ext4'}}},
      {partition:'bootfs',sha256:kernel.sha256,content:{version:'Linux 6.18.9-generic #5.4.3.2',filesystem:{type:'ext4'},
        kernels:[{release:'6.18.9-generic',build:'#5.4.3.2',build_info:'SMP PREEMPT_DYNAMIC Tue Jan  2 09:00:00 UTC 2024'}]}},
      {partition:'ESP',sha256:esp.sha256,content:{filesystem:{type:'fat16',label:'ESP',empty:true}}},
    ],
    ...(firmwareOnly ? {} : {ec:{member:'factory/fixture-ec.bin',size:16384,sha256:sha('a'),version_text:'EC fixture 2.0'}}),
    firmware_versions:[
      {name:'EC',member:'factory/fixture-ec.bin',sha256:sha('a'),version:2,cab_digests:[sha('d')]},
      {name:'U-Boot',member:'u-boot.bin',sha256:sha('3'),version:firmwareOnly ? 13 : 12,cab_digests:[sha('e')]},
      {name:'U-Boot',member:'rescue.bin',sha256:sha('f'),version:77}
    ]
  }}};
}

function fixture() {
  const reads = [], choices = [];
  const images = [primary,companion];
  function serve(req, res, url, json) {
    if (req.method === 'GET' && url.pathname === '/api/flash-capabilities') {
      json({supported:true,image_preparation_supported:true,board_serial:'26abd51e5bc2dbe1',binding_revision:2,
        profile:'Fixture',artifacts:images,storages:[],modes:['full','partitions']});
      return true;
    }
    if (req.method === 'GET' && url.pathname === '/api/image-library') {
      json({artifacts:images,tasks:[]});
      return true;
    }
    if (req.method !== 'POST' || !['/api/image-prepare','/api/image-workspace'].includes(url.pathname)) return false;
    let body='';
    req.on('data', chunk => {body += chunk;});
    req.on('end', () => {
      const request = JSON.parse(body);
      if (url.pathname === '/api/image-prepare') {
        reads.push(request);
        const image=images.find(item => item.id === request.id);
        if (image) return json({task:preparation(image)});
      } else {
        // The shared Web client sends the tab ID in the request header.
        choices.push({client_id:req.headers['x-decklab-client-id'], ...request});
        if (request.action === 'select-table' && request.id === primary.id && request.path === osLayout
            && request.table === altLayout && request.table_id === primary.id) {
          return json({task:{id:'fixture-revision-job',state:'completed',result:{
            artifact:revision,preparation_task:preparation(revision)}}});
        }
      }
      res.statusCode=400; json({error:'unexpected fixture catalogue operation'});
    });
    return true;
  }
  return {serve, reads, choices};
}

async function run({evaluate, rpc, out, catalogue, posts}) {
  const el = id => 'document.getElementById(' + JSON.stringify(id) + ')';
  const area = el('fl-image-information');
  async function wait(expression, name) {
    for (let i=0; i<100; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve,50));
    }
    throw new Error(name + ': ' + await evaluate('[' + el('fl-status') + '?.textContent,' + area + '?.textContent,' + el('is-status') + '?.textContent].join(" / ")'));
  }
  async function click(id) { await evaluate(el(id) + '.click()'); }
  const media = title => 'Array.from(' + area + '.querySelectorAll("section")).find(node=>node.querySelector("h4")?.textContent===' + JSON.stringify(title) + ')';
  const os = media('系统盘（OS）'), nor = media('NOR'), ec = media('EC');
  async function select(section, label) {
    const selected = await evaluate(`(() => {
      const select = (${section}).querySelector('select');
      const option = [...select.options].find(opt => opt.textContent === ${JSON.stringify(label)});
      if (!option || select.disabled) return false;
      select.value = option.value;
      select.dispatchEvent(new Event('change',{bubbles:true}));
      return true;
    })()`);
    assert.ok(selected, 'enabled option ' + label);
  }
  const shot = async name => fs.writeFileSync(path.join(out,name+'.png'),Buffer.from((await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await evaluate("document.querySelector('#grid [data-key=\"riscv-118\"]').click()");
  await click('b-flash');
  await wait(el('flash-dialog')+'?.open && '+el('fl-cache')+'?.disabled===false', 'normal flash workspace');
  await click('fl-cache');
  const use = `Array.from(document.querySelectorAll('#is-list .is-row')).find(row=>row.querySelector('strong')?.textContent===${JSON.stringify(primary.name)})?.querySelector('button')`;
  await wait('('+use+')?.textContent==="使用"','choose OS in downloaded images');
  await evaluate('('+use+').click()');
  await wait('('+os+')?.textContent.includes("OS fixture 1.0")','OS catalogue ready');
  await evaluate(el('fl-image-information-details')+'.querySelector("summary").click()');
  const content = await evaluate('('+os+').querySelector("table").innerText');
  assert.match(content,/ESP 为空 · fat16/);
  assert.match(content,/Linux 6\.18\.9-generic #5\.4\.3\.2 · ext4/);
  assert.match(await evaluate('('+os+').querySelector("table").textContent'), /SMP PREEMPT_DYNAMIC Tue Jan  2 09:00:00 UTC 2024/);
  assert.equal(await evaluate(area+".querySelectorAll('h4').length"),3);
  assert.equal(await evaluate('('+ec+').textContent.includes("EC fixture 2.0") && ('+ec+').textContent.includes('+JSON.stringify(sha('d'))+')'),true);
  assert.equal(await evaluate('('+nor+').textContent.includes("CAB 版本 12") && ('+nor+').textContent.includes('+JSON.stringify(sha('e'))+')'),true);
  assert.equal(await evaluate(area+'.textContent.includes("partition_flash.json")'),false);
  const ecDetails = '('+ec+').querySelector("table details")';
  await evaluate(ecDetails+'.querySelector("summary").click()');
  assert.ok(await evaluate(ecDetails+'.open && '+ecDetails+'.innerText.includes('+JSON.stringify(sha('d'))+')'));
  await shot('catalogue-primary');
  assert.equal(await evaluate('('+nor+').querySelector("label").firstChild.textContent'),'查看分区表');
  await select(nor,altNor);
  assert.equal(await evaluate('('+nor+').querySelector("table").textContent.includes("rescue.bin")'),true);
  assert.equal(await evaluate('('+nor+').querySelector("table").textContent.includes("77")'),false,'firmware digest mismatch');
  assert.deepEqual(catalogue.choices,[]);
  assert.equal(await evaluate(el('fl-artifact')+'.value'),primary.id);

  await select(os,altLayout);
  await wait(el('fl-artifact')+'.value==='+JSON.stringify(revision.id)+' && ('+os+')?.querySelector("table")?.textContent.includes("data.ext4")','apply OS table revision');
  assert.equal(catalogue.choices.length,1);
  const {request_id, client_id, ...choice} = catalogue.choices[0];
  assert.match(client_id,/^[a-f0-9]{32}$/);
  assert.equal(client_id, await evaluate('DeckLabUI.clientId'));
  assert.match(request_id,/^[a-f0-9]{32}$/);
  assert.deepEqual(choice,{action:'select-table',id:primary.id,path:osLayout,table_id:primary.id,table:altLayout});
  await shot('catalogue-revised');
  await select(os,osLayout);
  await wait(el('fl-artifact')+'.value==='+JSON.stringify(primary.id)+' && ('+os+')?.querySelector("table")?.textContent.includes("OS fixture 1.0")','restore original image and layout');
  assert.equal(catalogue.choices.length,1,'restoring original reuses the original artifact');
  await evaluate(el('fl-firmware')+'.value='+JSON.stringify(companion.id)+'; '+el('fl-firmware')+'.dispatchEvent(new Event("change",{bubbles:true}))');
  await wait('('+nor+')?.textContent.includes("CAB 版本 13")','selected companion firmware metadata');
  assert.equal(await evaluate('('+nor+').textContent.includes('+JSON.stringify(companion.name)+')'),true);
  assert.equal(await evaluate(el('fl-artifact')+'.value'),primary.id);
  await shot('catalogue-companion');
  await evaluate(el('fl-mode')+'.value="partitions"; '+el('fl-mode')+'.dispatchEvent(new Event("change",{bubbles:true}))');
  await wait('('+os+')?.querySelector("label")?.firstChild.textContent==="查看分区表"','partition mode offers local preview only');
  await select(os,altLayout);
  assert.ok(await evaluate('('+os+').querySelector("table").textContent.includes("data.ext4")'));
  assert.equal(await evaluate(el('fl-artifact')+'.value'),primary.id);
  assert.equal(catalogue.choices.length,1);
  assert.deepEqual(catalogue.reads.map(row=>row.id),[primary.id,companion.id]);
  assert.deepEqual(posts,[],'the only POSTs allowed are the recorded image-store operations');
  const receipt = {browser:(await rpc('Browser.getVersion')).product, imageIds:{original:primary.id, revision:revision.id, companion:companion.id}, preparations:catalogue.reads, selections:catalogue.choices, otherPosts:posts};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipt,null,2)+'\n');
  console.log('Normal flash catalogue passed with OS, NOR, EC and companion metadata, read-only preview, revision and restoration.');
}
function inspectedFixture() {
  const key = 'musepi2', serial = 'a1b2c3d4e5f60101', taskId = 'fixture-inspection';
  const dos = {id:'active', physical_device:'usb:0', partitions:[{name:'rootfs',offset:1048576,size:4194304}]};
  const inspection = {layout_digest:'fixture-live-layout',storages:[dos]};
  const task = {id:taskId, kind:'flash', state:'running', created:1795500000, board_targets:[serial],
    progress:{phase:'awaiting-selection'}, flash:{operation:'nor-workspace',inspection,write_result:'not-started'}};
  const catalogue = [
    {name:altLayout,format:'gpt',selected:false,partitions:[{name:'optional',payload:'optional.img',available:false}]},
    {name:osLayout,format:'gpt',selected:true,partitions:[{name:'rootfs',payload:'<b>rootfs.ext4</b>'}]},
    {name:norLayout,format:'mtd',selected:true,partitions:[{name:'uboot',payload:'u-boot.bin'}]},
    {name:'partition_flash.json',format:'mtd',selected:false,partitions:[]}
  ];
  const requests = [];
  let held, revisedPolls = 0;
  const revisedLayout = 'fixture-revised-live-layout';

  function serve(req, res, url, json) {
    if (req.method === 'GET') {
      if (url.pathname === '/api/flash-capabilities') {
        json({supported:true,binding_revision:2,artifacts:url.searchParams.get('key') === key ? [primary] : [],
          storages:[],modes:['full','partitions']});
      } else if (url.pathname === '/api/image-library') json({artifacts:[primary],tasks:[]});
      else if (url.pathname === '/api/tasks') json({tasks:url.searchParams.get('target_serial') === serial ? [task] : []});
      else if (url.pathname === '/api/task' && url.searchParams.get('id') === taskId) {
        if (task.flash.inspection.layout_digest === revisedLayout) revisedPolls++;
        json({task});
      }
      else return false;
      return true;
    }
    if (req.method !== 'POST' || url.pathname !== '/api/flash-selection') return false;
    let body = '';
    req.on('data', chunk => { body += chunk; });
    req.on('end', () => {
      const payload = JSON.parse(body);
      requests.push(payload);
      if (payload.id !== taskId || payload.preview !== true || payload.serial !== serial || payload.artifact_id !== primary.id) {
        res.statusCode = 409;
        return json({error:'Fixture expects a preview of the original board and source'});
      }
      const response = {inspection:task.flash.inspection,
        plan:{id:'fixture-inspected-plan-' + requests.length,verify:payload.verify,writes:[],catalogue}};
      if (requests.length === 1) json(response);
      else held = () => json(response);
    });
    return true;
  }
  return {serve, key, serial, requests, revisedLayout, get revisedPolls() { return revisedPolls; },
    reviseLayout() { task.flash.inspection = {...inspection,layout_digest:revisedLayout}; }, resolve() { held(); }};
}

async function runInspected({evaluate, rpc, out, inspected, posts}) {
  const host = '#fl-package-contents';
  async function wait(expression) {
    for (let i=0; i<100; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve,50));
    }
    const state = await evaluate(`Object.fromEntries(['fl-board','fl-status','fl-task-id','fl-mode','fl-artifact',
      'is-status','fl-package-contents'].map(id=>{const node=document.getElementById(id);return [id,node?.value||node?.textContent];}))`);
    throw new Error('Timed out: ' + expression + ' · ' + JSON.stringify({state, requests:inspected.requests, posts}));
  }
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  await click('#grid [data-key="' + inspected.key + '"]');
  await click('#b-flash');
  await wait('document.querySelector("#fl-task-id")?.textContent.includes("fixture-inspection") && ' +
    'document.querySelector("#fl-cache")?.checkVisibility() && !document.querySelector("#fl-cache").disabled');
  await click('#fl-cache');
  const use = 'Array.from(document.querySelectorAll("#is-list .is-row")).find(r=>r.querySelector("strong")?.textContent==="fixture-os.zip")?.querySelector("button")';
  await wait(use + '?.textContent==="使用"');
  await evaluate(use + '.click()');
  await wait('document.querySelector("' + host + '")?.textContent.includes("u-boot.bin")');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${host} > div > strong'), x => x.textContent)`),
    ['镜像包内系统分区','镜像包内 NOR 分区']);
  assert.equal(await evaluate(`document.querySelector('${host} > details').open`),false);
  assert.ok(await evaluate(`document.querySelector('${host}').textContent.includes('<b>rootfs.ext4</b>')`));
  assert.equal(await evaluate(`document.querySelectorAll('${host} b').length`),0);
  assert.equal(await evaluate(`document.querySelector('${host}').textContent.includes('partition_flash.json')`),false);
  await evaluate(`window.inspectedSummary=document.querySelector('${host} > details > summary'); window.inspectedSummary.focus();`);
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r'});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
  await wait(`document.querySelector('${host} > details').open`);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait(`document.querySelector('${host}').textContent.includes('payload not bundled')`);
  assert.ok(await evaluate(`window.inspectedSummary===document.activeElement &&
    window.inspectedSummary.parentElement.open && window.inspectedSummary.parentElement.innerText.includes('optional.img')`));
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  fs.writeFileSync(path.join(out,'inspected-catalogue.png'),Buffer.from(
    (await rpc('Page.captureScreenshot',{format:'png'})).data,'base64'));
  await evaluate(`{const verify=document.querySelector('#fl-verify');verify.value='if-supported';
    verify.dispatchEvent(new Event('change',{bubbles:true}));}`);
  await wait(`document.querySelector('${host}').childElementCount===0 &&
    document.querySelector('#fl-status').textContent.includes('正在解析')`);
  for (let i=0; inspected.requests.length < 2 && i<100; i++) await new Promise(resolve=>setTimeout(resolve,50));
  assert.equal(inspected.requests.length,2);
  inspected.reviseLayout();
  for (let i=0; inspected.revisedPolls < 1 && i<100; i++) await new Promise(resolve=>setTimeout(resolve,50));
  assert.ok(inspected.revisedPolls > 0, 'task polling read the revised board layout before the old reply');
  inspected.resolve();
  for (let i=0; inspected.requests.length < 3 && i<100; i++) await new Promise(resolve=>setTimeout(resolve,50));
  assert.equal(inspected.requests.length,3,'the stale reply cannot mark the revised layout inspected');
  assert.equal(inspected.requests[2].layout_digest,inspected.revisedLayout);
  assert.equal(inspected.requests[2].plan_id,undefined);
  assert.equal(await evaluate(`document.querySelector('${host}').childElementCount`),0);
  inspected.resolve();
  await wait('document.querySelector("' + host + '")?.textContent.includes("u-boot.bin")');
  await evaluate(`{const verify=document.querySelector('#fl-verify');verify.value='none';
    verify.dispatchEvent(new Event('change',{bubbles:true}));}`);
  for (let i=0; inspected.requests.length < 4 && i<100; i++) await new Promise(resolve=>setTimeout(resolve,50));
  assert.equal(inspected.requests.length,4);
  await click('#fl-close');
  await click('#b-home');
  await click('#grid [data-key="riscv-118"]');
  await click('#b-flash');
  await wait('document.querySelector("#flash-dialog")?.open && document.querySelector("#fl-board")?.textContent.includes("riscv-118")');
  inspected.resolve();
  await evaluate('new Promise(resolve=>setTimeout(resolve,200))');
  assert.equal(await evaluate(`document.querySelector('${host}').childElementCount`),0);
  assert.equal(await evaluate('document.querySelector("#fl-status").textContent.includes("已按刷机配置识别")'),false);
  assert.deepEqual(posts,[], 'inspection only submits the scoped preview operations');
  const receipt = {browser:(await rpc('Browser.getVersion')).product, previews:inspected.requests.length,
    keyboard:true, localeKeepsFocus:true, lateReplyIgnored:true, revisedLayoutReinspected:true, otherPosts:posts};
  fs.writeFileSync(path.join(out,'receipt.json'),JSON.stringify(receipt,null,2)+'\n');
  console.log('Executor image catalogue passed: selected and bundled tables, literal paths, keyboard, live language and stale device replies.');
}

module.exports={fixture,run,inspectedFixture,runInspected};
