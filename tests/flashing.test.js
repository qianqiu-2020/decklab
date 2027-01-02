'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {prepareElements, loadPreact} = require('./preact-dom');
const {transformSync} = require('../frontend/node_modules/esbuild');
const flashScript = new vm.Script(transformSync(fs.readFileSync(path.join(__dirname, '../static/flashing.js'), 'utf8'),
  {format:'cjs'}).code, {filename:'flashing.js'});

class Element {
  constructor(tag = 'div', register) {
    this.tagName = tag; this.register = register; this.children = []; this.events = {}; this.dataset = {}; this.style = {};
    this.title = ''; this.multiple = false; this.accept = ''; this.indeterminate = false;
    this.value = ''; this.files = []; this.checked = false; this.disabled = false; this.hidden = false; this.onclick = this.ontoggle = null;
  }
  get id() { return this.elementId; }
  set id(value) { this.elementId = value; if (value && this.register) this.register(value, this); }
  get max() { return Number(this.getAttribute('max')) || 1; }
  set max(value) { this.setAttribute('max', String(value)); }
  get childElementCount() { return this.children.filter(child => child.nodeType === 1).length; }
  get parentElement() { return this.parentNode ?? null; }
  get open() { return this.getAttribute('open') !== null; }
  set open(value) { if (value) this.setAttribute('open', ''); else this.removeAttribute('open'); }
  set textContent(value) { this.content = value; this.children = []; }
  get textContent() { return String(this.content || '') + this.children.map(item => item.textContent).join(''); }
  appendChild(child) { return this.insertBefore(child, null); }
  insertBefore(child, sibling) {
    if (child === sibling) return child;
    if (child.parentNode) child.parentNode.removeChild(child);
    this.children = this.children.filter(item => item !== child);
    const index = this.children.indexOf(sibling);
    this.children.splice(index === -1 ? this.children.length : index, 0, child);
    child.parentNode = this;
    return child;
  }
  setAttribute(name, value) {
    (this.attributes ||= {})[name] = value;
    if (name === 'id') this.id = value;
    if (name === 'class') this.className = String(value);
    const data = dataKey(name);
    if (data) this.dataset[data] = String(value);
  }
  getAttribute(name) { return this.attributes?.[name] ?? null; }
  removeAttribute(name) {
    if (this.attributes) delete this.attributes[name];
    if (name === 'class') this.className = '';
    const data = dataKey(name);
    if (data) delete this.dataset[data];
  }
  addEventListener(type, fn) { (this.events[type] ||= []).push(fn); }
  removeEventListener(type, fn) { this.events[type] = (this.events[type] || []).filter(handler => handler !== fn); }
  emit(type, event = {}) {
    for (const fn of [...(this.events[type] || [])]) fn.call(this, {type, target:this, currentTarget:this, ...event});
  }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  click() { if (!this.disabled) this.emit('click'); }
  show() { this.open = true; }
  showModal() { this.show(); }
  close() { this.open = false; }
  focus() { this.focused = true; }
}
prepareElements(Element);
for (const event of ['change', 'input', 'mouseenter', 'mouseleave', 'focus', 'blur', 'paste', 'keydown']) Element.prototype['on' + event] = null;

function dataKey(name) {
  return name.startsWith('data-') ? name.slice(5).replace(/-([a-z])/g, (_, letter) => letter.toUpperCase()) : '';
}

function harness(storage, controls = {}, now = Date.now) {
  const elements = new Map(), requests = [], timers = new Map(), paths = []; let timer = 0, imageChoice, imagePicker;
  const make = tag => new Element(tag, (id, node) => elements.set(id, node));
  const get = id => {
    if (!elements.has(id)) elements.set(id, make(id.endsWith('-dialog') ? 'dialog' : 'div'));
    return elements.get(id);
  };
  const Clock = class extends Date { static now() { return now(); } };
  const sandbox = {document: {createElement: make, createElementNS: (_, tag) => make(tag)}, Uint8Array, Date: Clock, Math, URL, URLSearchParams, AbortController,
    btoa: value => Buffer.from(value, 'binary').toString('base64'),
    setTimeout: fn => { timers.set(++timer, fn); return timer; }, clearTimeout: id => timers.delete(id),
    crypto: {getRandomValues: values => values.fill(++timer)}, module:{exports:{}}};
  if (storage) sandbox.localStorage = {getItem:key => storage.get(key), setItem:(key,value) => storage.set(key,value)};
  if (storage) sandbox.sessionStorage = {getItem:key => storage.get(key) || null,
    setItem:(key,value) => storage.set(key,value), removeItem:key => storage.delete(key)};
  sandbox.window = sandbox;
  sandbox.confirm = controls.confirm || (() => true);
  sandbox.DeckLabI18n = controls.i18n;
  loadPreact(sandbox);
  flashScript.runInNewContext(sandbox);
  const api = sandbox.module.exports.flashing.create({byId: get, formatBytes: value => value + ' B', ...controls,
    openImageStore: (choose,picker) => {imageChoice=choose;imagePicker=picker;},
    fetch: (url, options = {}) => new Promise((resolve, reject) => { paths.push(String(url).split('?')[0]); requests.push({url, options,
      payload: options.body && JSON.parse(options.body), reject,
      resolve: (data, status = 200) => resolve({ok: status < 400, status, json: async () => data})}); }) });
  function take(prefix) { const index = requests.findIndex(entry => entry.url.startsWith(prefix));
    assert.notEqual(index, -1, 'missing request ' + prefix); return requests.splice(index, 1)[0]; }
  return {api, get, requests, timers, paths, take, chooseImage:item=>imageChoice(item), imagePicker:()=>imagePicker};
}
async function drain() { for (let i = 0; i < 12; i++) await Promise.resolve(); }
const board = {key: 'board-1', serial: 'SN-1', label: 'Pico'};
const artifact = {id: 'image-1', name: 'image.bin', size: 32, sha256: 'a'.repeat(64)};
const capabilities = {supported: true, stream_flash_extended:true, eeprom_identity_supported:true, binding_revision: 7, profile: 'test-board',
  modes: ['full', 'partitions'], artifacts: [artifact], console: null,
  executor: {provider: 'goflash', node: 'local', endpoint: 'usb-slot-1'}, storages: [
    {id: 'disk-a', name: 'eMMC', partitions: [{id: 'rootfs-a', name: 'rootfs', size: 64}]},
    {id: 'disk-b', name: 'SD', partitions: [{id: 'rootfs-b', name: 'rootfs', size: 128}]}]};
async function open(h) {
  h.api.open(board); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
}
function partitionRows(h) {
  return h.get('fl-partitions').children.filter(row => row.className === 'fl-partition').map(row => {
    const label = row.children.find(child => child.tagName === 'label');
    const [current, replacement] = row.children.filter(child => child.className === 'fl-content');
    return {
      node:row, storageId:row.dataset.storageId, partitionId:row.dataset.partitionId, current,
      checkbox:label.children.find(child => child.tagName === 'input' && (child.type || child.getAttribute('type')) === 'checkbox'),
      artifactSelect:replacement.children.find(child => child.tagName === 'select'),
      chooseFile:replacement.children.find(child => child.className === 'fl-choose-file'),
      sourceName:replacement.children.find(child => child.className === 'fl-partition-source'),
      payload:replacement.children.find(child => child.className === 'fl-partition-payload'),
    };
  });
}
function checkPartition(row, checked = true) {
  row.checkbox.checked = checked;
  row.checkbox.emit('change');
}
function choosePartitionArtifact(row, id) {
  checkPartition(row);
  if (row.artifactSelect.value !== id) {
    assert.ok(row.artifactSelect.children.some(option => option.value === id), 'partition offers the chosen artifact');
    row.artifactSelect.value = id;
    row.artifactSelect.emit('change');
  }
}
const tests = [];
function test(name, fn) { tests.push([name, fn]); }

test('cancelling an image upload aborts the current chunk and removes only its partial artifact', async () => {
  const h = harness(); await open(h);
  h.get('fl-files').files = [{name:'new-image.bin',size:4,
    slice:()=>({arrayBuffer:async()=>new Uint8Array([1,2,3,4]).buffer})}];
  h.get('fl-files').emit('change');
  h.take('/api/artifact-create').resolve({artifact:{id:'partial'}});
  await drain();
  const append=h.take('/api/artifact-append');
  assert.equal(h.get('fl-upload-cancel').hidden,false);
  h.get('fl-upload-cancel').click();
  assert.equal(append.options.signal.aborted,true);
  append.reject(new Error('aborted'));await drain();
  const cleanup=h.take('/api/artifact-delete');
  assert.equal(cleanup.payload.id,'partial');
  cleanup.resolve({ok:true});await drain();
  assert.equal(h.get('fl-artifact').value,artifact.id);
  assert.equal(h.get('fl-upload-cancel').hidden,true);
  assert.equal(h.requests.some(req=>req.url==='/api/artifact-seal'),false);
});

test('image preparation is independent, reports byte progress and gates preview until complete', async () => {
  const h=harness(); h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.get('fl-artifact').value=artifact.id; h.get('fl-artifact').emit('change');
  const request=h.take('/api/image-prepare'); assert.equal(request.payload.id,artifact.id);
  assert.equal(request.payload.serial,undefined);assert.equal(h.get('fl-plan').disabled,true);
  request.resolve({task:{id:'prepare-one',kind:'image-prepare',state:'running',progress:{phase:'checking-payloads',done:16,total:32}}}); await drain();
  assert.match(h.get('fl-image-preparation-status').textContent,/校验包内文件/);
  assert.match(h.get('fl-image-preparation-bytes').textContent,/50%/);
  h.get('fl-close').click();h.api.open({...board});await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/image-prepare'),false);
  h.take('/api/task?id=prepare-one').resolve({task:{id:'prepare-one',state:'completed',result:{preparation:{catalogue:[{name:'partition_universal.json',format:'gpt',selected:true,partitions:[{name:'rootfs'}]}]}}}});await drain();
  assert.equal(h.get('fl-plan').disabled,false);assert.match(h.get('fl-image-information').textContent,/rootfs/);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('old image receipts missing kernel and ESP details refresh once without starting a board task', async () => {
  for (const [metadata_version, content, outdated] of [
    [undefined, {filesystem:{type:'fat16',label:'ESP'}}, true],
    [undefined, {boot:{entries:['vmlinuz-6.18.9']}}, true],
    [2, {version:'Linux 6.18.9',kernels:[{release:'6.18.9'}]}, true],
    [2, {partitions:[{boot:{kernel_files:['/vmlinuz-6.18.9']}}]}, true],
    [2, {filesystem:{type:'fat16',label:'ESP',empty:true}}, false],
    [3, {kernels:[{release:'6.18.9'}]}, false],
  ]) {
    const h=harness(), archive={...artifact,name:'system.tar.gz'};
    const receipt = version => ({id:'prepared',kind:'image-prepare',state:'completed',outcome:'acknowledged',
      result:{artifact:archive,preparation:{metadata_version:version,payload_metadata:[{partition:'bootfs',content}]}}});
    h.api.open(board);
    h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[archive],image_preparation_supported:true});
    await drain();
    h.take('/api/tasks').resolve({tasks:[]});await drain();
    h.get('fl-cache').click();
    h.chooseImage({...archive,preparation_task:receipt(metadata_version)});await drain();
    if (outdated) {
      const refresh=h.take('/api/image-prepare');
      assert.equal(refresh.payload.id,archive.id);
      refresh.resolve({task:receipt(3)});await drain();
    }
    noPendingFlash(h);
    assert.equal(h.get('fl-plan').disabled,false);
  }
});

test('only a confirmed fresh local archive reports parallel verification in the preparation result', async () => {
  const archive = {...artifact, name:'local.tar.gz'};
  const preparation = {decoder:'pgzip', parallel_readback:true, reused:false};
  const receipt = {id:'prepared', kind:'image-prepare', state:'completed', outcome:'acknowledged',
    result:{artifact:archive, preparation}};
  async function status(task, restored = false) {
    const h = harness();
    h.api.open(board);
    h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[archive],image_preparation_supported:true});
    await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    if (restored) {
      h.get('fl-cache').click();
      h.chooseImage({...archive, preparation_task:task}); await drain();
      assert.equal(h.requests.some(r => r.url === '/api/image-prepare'), false);
    } else {
      h.get('fl-artifact').value = archive.id; h.get('fl-artifact').emit('change');
      h.take('/api/image-prepare').resolve({task}); await drain();
    }
    return h.get('fl-image-preparation-status').textContent;
  }
  const ready = '镜像已准备，可复用于其他板卡';
  assert.equal(await status(receipt), ready + ' · 已并行校验');
  assert.equal(await status(receipt, true), ready + ' · 已并行校验');
  for (const delta of [{reused:true}, {reused:undefined}, {decoder:'rapidgzip'},
    {parallel_readback:false}, {parallel_readback:undefined}, {parallel_readback:'true'}]) {
    assert.equal(await status({...receipt, result:{artifact:archive, preparation:{...preparation,...delta}}}), ready);
  }
  for (const delta of [{outcome:'unknown'}, {outcome:undefined}, {error:'not confirmed'}, {kind:'image-download'}, {flash:{recovery_required:true}},
    {result:{artifact:{...archive,name:'https://example.test/local.tar.gz'},preparation}},
    {result:{artifact:{...archive,id:'another'},preparation}}, {result:{artifact,preparation}}]) {
    assert.equal(await status({...receipt,...delta}), ready);
  }
  assert.equal(await status({...receipt,state:'failed',error:'previous failure'}), 'previous failure');
  assert.equal(await status({...receipt,state:'cancelled'}), '已取消镜像准备，可更换镜像。');
});

test('normal flash can cancel each extraction and choose a new image while cancellation completes', async () => {
  const h=harness();
  h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const firmware={id:'wrong-firmware',name:'Firmware-K3.tar.gz'};
  h.get('fl-cache').click();
  h.chooseImage({id:'wrong-image',name:'Debian-K3.tar.gz',firmware});
  const os={id:'os-extraction',kind:'image-prepare',state:'running',progress:{phase:'expanding-image'}};
  const fw={...os,id:'firmware-extraction'};
  h.take('/api/image-prepare').resolve({task:os});
  h.take('/api/image-prepare').resolve({task:fw}); await drain();
  assert.equal(h.get('fl-image-preparation-cancel').hidden,false);
  assert.equal(h.get('fl-firmware-cancel').hidden,false);
  h.get('fl-firmware-cancel').click();
  const cancelFirmware=h.take('/api/task-cancel');
  assert.equal(cancelFirmware.payload.id,fw.id);
  assert.equal(h.get('fl-firmware-cancel').disabled,true);
  assert.equal(h.get('fl-image-preparation-cancel').disabled,false);
  cancelFirmware.resolve({task:{...fw,cancel_requested:true}}); await drain();
  h.take('/api/task?id=firmware-extraction').resolve({task:{...fw,state:'cancelled',error:'task cancelled'}});
  await drain();
  assert.match(h.get('fl-firmware-status').textContent,/已取消配套固件准备/);

  h.get('fl-image-preparation-cancel').click();
  const cancelOS=h.take('/api/task-cancel');
  assert.equal(cancelOS.payload.id,os.id);
  assert.match(h.get('fl-image-preparation-status').textContent,/正在取消镜像准备/);
  const replacement={id:'correct-image',name:'Bianbu-K3.tar.gz'};
  h.get('fl-cache').click(); h.chooseImage(replacement);
  const prepareReplacement=h.take('/api/image-prepare');
  assert.equal(prepareReplacement.payload.id,replacement.id);
  h.take('/api/task?id=os-extraction').resolve({task:{...os,state:'cancelled',error:'task cancelled'}});
  cancelOS.resolve({task:{...os,cancel_requested:true}}); await drain();
  assert.equal(h.get('fl-artifact').value,replacement.id);
  assert.equal(h.get('fl-firmware').value,'');
  assert.equal(h.get('fl-image-preparation-status').textContent,'等待准备镜像');
  prepareReplacement.resolve({task:{...os,id:'replacement-extraction',state:'completed'}});
  await drain();
  assert.equal(h.get('fl-plan').disabled,false);

  h.get('fl-artifact').value='wrong-image'; h.get('fl-artifact').emit('change');
  assert.match(h.get('fl-image-preparation-status').textContent,/已取消镜像准备/);
  assert.equal(h.get('fl-image-preparation-retry').hidden,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('after reconnect only an exact automatic preparation retry can enable preview', async () => {
  const id='1'.repeat(24), next='2'.repeat(24);
  for (const [active,change,wrongResult] of [[false,null],[true,null],[true,'stale'],[false,{artifact_id:'other'}],
    [false,{retry_of:'wrong'}],[true,{image_sha256:'e'.repeat(64)}],[false,null,true],[true,null,true]]) {
    const h=harness();h.api.open(board);
    h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true});await drain();
    h.take('/api/tasks').resolve({tasks:[]});await drain();
    h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');
    const flash={native_image_prepare:true,operation:'image-preparation',artifact_id:artifact.id,image_sha256:artifact.sha256,
      write_result:'not-started',recovery_required:false,cleanup_confirmed:true};
    h.take('/api/image-prepare').resolve({task:{id,kind:'image-prepare',state:'running'}});await drain();
    if (active) {
      h.take('/api/task?id='+id).resolve({task:{id,kind:'image-prepare',state:'interrupted',
        image_recovery_pending:true,flash:{...flash,attempt_id:id,recovery_required:true,cleanup_confirmed:false}}});
      await drain();
      assert.equal(h.get('fl-plan').disabled,true);
      assert.equal(h.get('fl-image-recovery').hidden,true);
      assert.match(h.get('fl-image-preparation-status').textContent,/自动恢复/);
      const poll=[...h.timers.values()][0];poll();await drain();
      if (change==='stale') {
        h.take('/api/task?id='+id).resolve({task:{id:'different',kind:'image-prepare',state:'completed'}});
        await drain();
        assert.match(h.get('fl-image-preparation-status').textContent,/不匹配/);
        assert.equal(h.get('fl-image-recovery').hidden,true);
        assert.equal(h.get('fl-image-preparation-retry').hidden,true);
        assert.equal(h.get('fl-plan').disabled,true);
        continue;
      }
    }
    h.take('/api/task?id='+id).resolve({task:{id,kind:'image-prepare',state:'interrupted',outcome:'unknown',
      flash:{...flash,attempt_id:id,recovery_confirmation:{attempt_id:id,actor:'collector',
        process_stopped_confirmed:true,retry_task_id:next}}}});await drain();
    assert.equal(h.get('fl-plan').disabled,true);
    const lookup=h.take('/api/task?id='+next);
    assert.equal(lookup.payload,undefined);
    const replacement={id:next,kind:'image-prepare',state:'running',flash:{...flash,retry_of:id,attempt_id:next}};
    if (active) {
      lookup.resolve({task:replacement});await drain();
      assert.equal(h.get('fl-plan').disabled,true);
    }
    (active?h.take('/api/task?id='+next):lookup).resolve({task:{...replacement,state:'completed',outcome:'acknowledged',
      flash:{...replacement.flash,...change},result:{artifact:wrongResult?{...artifact,id:'other'}:artifact,preparation:{metadata_version:3}}}});
    await drain();
    assert.equal(h.get('fl-plan').disabled,!!change||!!wrongResult);
    assert.equal(h.get('fl-image-recovery').hidden,true);
    assert.equal(h.requests.some(r=>['/api/task-start','/api/flash-plan','/api/image-prepare'].includes(r.url)),false);
  }
});

test('image recovery reads the original confirmation after a lost reply without starting a board action', async () => {
  const h=harness();h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');
  const original={id:'unknown-image-original',kind:'image-prepare',state:'interrupted',outcome:'unknown',error:'original process requires recovery',
    flash:{recovery_required:true,attempt_id:'original-image-attempt'}};
  h.take('/api/image-prepare').resolve({task:original});await drain();
  assert.equal(h.get('fl-image-recovery').hidden,false);assert.equal(h.get('fl-image-preparation-retry').hidden,true);
  h.get('fl-image-stopped').checked=true; h.get('fl-image-stopped').emit('change');
  h.get('fl-image-recovery-reason').value='confirmed process stopped'; h.get('fl-image-recovery-reason').emit('input');
  await drain();
  h.get('fl-image-recover').click();const recover=h.take('/api/image-prepare');
  assert.equal(recover.payload.action,'recover');assert.equal(recover.payload.task_id,original.id);
  assert.equal(recover.payload.attempt_id,original.flash.attempt_id);assert.equal(recover.payload.serial,undefined);
  recover.reject(new Error('connection lost after accepting the recovery'));await drain();
  const lookup=h.take('/api/task?id=' + original.id);
  assert.equal(lookup.payload,undefined);
  lookup.resolve({task:{...original,flash:{...original.flash,recovery_required:false,recovery_confirmation:{
    attempt_id:original.flash.attempt_id,actor:'web',reason:recover.payload.reason,process_stopped_confirmed:true,
  }}}});await drain();
  assert.equal(h.get('fl-image-recovery').hidden,true);assert.equal(h.get('fl-image-preparation-retry').hidden,false);
  assert.equal(h.requests.some(r=>['/api/task-start','/api/flash-plan','/api/image-prepare'].includes(r.url)),false);
});

test('refresh restores the selected image and options but refreshes board capabilities', async () => {
  const storage=new Map(), first=harness(storage);await open(first);
  first.get('fl-verify').value='none';first.get('fl-verify').emit('change');
  const next=harness(storage);next.api.open({...board});next.take('/api/flash-capabilities').resolve(capabilities);await drain();
  next.take('/api/tasks').resolve({tasks:[]});await drain();
  assert.equal(next.get('fl-artifact').value,artifact.id);assert.equal(next.get('fl-verify').value,'none');
  assert.equal(next.get('fl-start').disabled,true);
});

test('two IDs for the same OS archive cannot silently become an OS plus firmware plan', async () => {
  const storage = new Map(), h = harness(storage); await open(h);
  const firmware = {...artifact, id:'other-id', name:'renamed.zip'};
  const os = {...artifact, id:'os', name:'system.zip', firmware};
  h.get('fl-cache').click(); h.chooseImage(os); await drain();
  const choice = h.get('fl-firmware');
  assert.equal(choice.value, firmware.id);
  assert.match(h.get('fl-firmware-status').textContent, /同一份文件/);
  assert.equal(h.get('fl-plan').disabled, true);
  h.get('fl-plan').click();
  assert.equal(h.requests.some(r => r.url === '/api/flash-plan' || r.url === '/api/task-start'), false);
  const next = harness(storage);
  next.api.open({...board});
  next.take('/api/flash-capabilities').resolve({...capabilities, artifacts:[{...os, firmware:undefined}, firmware]});
  await drain(); next.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(next.get('fl-artifact').value, os.id);
  assert.equal(next.get('fl-firmware').value, firmware.id);
  assert.match(next.get('fl-firmware-status').textContent, /同一份文件/);
  assert.equal(next.get('fl-plan').disabled, true);
  assert.equal(next.requests.some(r => r.url === '/api/flash-plan' || r.url === '/api/task-start'), false);
  choice.value = ''; choice.emit('change'); await drain();
  assert.equal(h.get('fl-firmware-status').textContent, '');
  assert.equal(h.get('fl-plan').disabled, false);
  h.get('fl-plan').click();
  const {payload} = h.take('/api/flash-plan');
  assert.equal(payload.artifact_id, os.id);
  assert.equal(payload.firmware_artifact_id, undefined);
});

test('choosing an OS with its optional firmware previews both and clearing it restores a single image', async () => {
  const h=harness();await open(h);
  const firmware={id:'paired-fw',name:'Debian-13-Firmware-K3.tar.gz',size:100,sha256:'b'.repeat(64)};
  const os={id:'paired-os',name:'Debian-13-GNOME-K3.tar.gz',size:200,sha256:'c'.repeat(64),firmware};
  h.get('fl-cache').click();h.chooseImage(os);await drain();
  assert.equal(h.get('fl-artifact').value,os.id);assert.equal(h.get('fl-firmware').value,firmware.id);
  h.get('fl-plan').click();const paired=h.take('/api/flash-plan');
  assert.equal(paired.payload.artifact_id,os.id);assert.equal(paired.payload.firmware_artifact_id,firmware.id);
  paired.resolve({plan:{id:'pair-preview',ready:true,components:[{label:'Firmware',name:firmware.name,ready:true},{label:'OS',name:os.name,ready:true}],writes:[{storage:'NOR',partition:'fsbl',size:100},{storage:'scsi:0',partition:'rootfs',size:200}]}});await drain();
  assert.match(h.get('fl-preview').textContent,/Firmware/);assert.ok(h.get('fl-preview').textContent.includes(os.name));
  h.get('fl-firmware').value='';h.get('fl-firmware').emit('change');assert.equal(h.get('fl-start').disabled,true);
  h.get('fl-plan').click();const single=h.take('/api/flash-plan');assert.equal(single.payload.firmware_artifact_id,undefined);
  single.resolve({plan:{id:'single-preview',writes:[{storage:'scsi:0',partition:'rootfs',size:200}]}});await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('an earlier library choice cannot overwrite a later firmware selection on the same image', async () => {
  const h = harness(); await open(h);
  const paired = {...artifact, id:'paired-fw', name:'Firmware.tar.gz'};
  const os = {...artifact, id:'paired-os', name:'OS.tar.gz', firmware:paired};
  h.get('fl-cache').click(); h.chooseImage(os);
  h.get('fl-firmware-choose').click();
  const choice = h.get('fl-firmware');
  assert.equal(choice.value, paired.id);
  choice.value = ''; choice.emit('change');
  assert.throws(() => h.chooseImage({...paired, id:'late-firmware'}), /重新选择配套固件/);
  assert.equal(choice.value, '');
  h.get('fl-plan').click();
  const {payload} = h.take('/api/flash-plan');
  assert.equal(payload.artifact_id, os.id);
  assert.equal(payload.firmware_artifact_id, undefined);
});

test('manually replace an automatic firmware from disk or library without replacing the OS', async () => {
  const h = harness(); await open(h);
  const original = {...artifact, id:'paired', name:'Firmware.tar.gz'};
  const os = {...artifact, id:'os', name:'Debian-OS.tar.gz', sha256:'b'.repeat(64), firmware:original};
  h.get('fl-cache').click(); h.chooseImage(os); await drain();
  h.get('fl-firmware-choose').click();
  assert.equal(h.imagePicker().firmwareOnly, true);
  assert.equal(h.imagePicker().excludeId, os.id);
  assert.throws(() => h.chooseImage(os), /不同的固件包/);
  h.chooseImage({...artifact,id:'cached',name:'custom.zip'});
  assert.equal(h.get('fl-firmware').value,'cached');
  h.get('fl-firmware-local').click();
  const input = h.get('fl-firmware-file');
  input.files = [{name:'nightly.tar.gz',size:1,slice:()=>({arrayBuffer:async()=>new Uint8Array([1]).buffer})}];
  input.emit('change');
  const local = {...artifact,id:'local',name:'nightly.tar.gz',size:1};
  const create = h.take('/api/artifact-create'); assert.equal(create.payload.name,local.name);
  create.resolve({artifact:local}); await drain();
  h.take('/api/artifact-append').resolve({artifact:{received:1}}); await drain();
  h.take('/api/artifact-seal').resolve({artifact:local}); await drain();
  assert.equal(h.get('fl-artifact').value,os.id);
  assert.equal(h.get('fl-firmware').value,local.id);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.artifact_id,os.id);
  assert.equal(preview.payload.firmware_artifact_id,local.id);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('a K1 target identifies a retained K3 package and a mismatched companion before preview', async () => {
  const fw = {id:'fw',name:'Debian-13-Firmware-K3-v1.0rc1-202611172035.tar.gz',size:10};
  const wrong = {id:'os',name:'Debian-13-GNOME-K3-v1.0rc1-202611170510.tar.gz',size:20};
  const good = {id:'new',name:'Debian-13-GNOME-K1-v1.0rc1-202611172255.tar.gz',size:20,firmware:fw};
  const h=harness(new Map([['decklab-flash-image',JSON.stringify({id:wrong.id,mode:'full',firmware:fw.id})]]));
  h.api.open(board); h.take('/api/flash-capabilities').resolve({...capabilities,chip:'k1',artifacts:[wrong,fw]});
  await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-plan').disabled,true);
  assert.ok(h.get('fl-chip-warning').textContent.includes(wrong.name));
  h.get('fl-cache').click();h.chooseImage(good);await drain();
  assert.equal(h.get('fl-plan').disabled,true);
  assert.ok(h.get('fl-chip-warning').textContent.includes(fw.name));
  h.get('fl-firmware').value=''; h.get('fl-firmware').emit('change');
  assert.equal(h.get('fl-plan').disabled,false);
  assert.equal(h.get('fl-chip-warning').hidden,true);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('paired image view groups NOR and OS with file sizes and independent versions', async () => {
  const h = harness();
  h.api.open(board); h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true});
  await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const fw = {id:'firmware',name:'Firmware-K3.tar.gz',size:100};
  const os = {id:'os',name:'Debian-GNOME-K3.tar.gz',size:200,firmware:fw};
  h.get('fl-cache').click(); h.chooseImage(os); await drain();
  for (let i=0;i<2;i++) {
    const request=h.take('/api/image-prepare'), isOS=request.payload.id===os.id;
    const part=isOS?'rootfs':'opensbi', file=isOS?'rootfs.ext4':'fw_dynamic.itb';
    const sha='a'.repeat(64), cab='c'.repeat(64);
    request.resolve({task:{id:'job-'+request.payload.id,state:'completed',result:{preparation:{
      catalogue:[{name:'layout.json',selected:true,format:isOS?'gpt':'mtd',partitions:[{name:part,payload:file,sha256:sha},
        ...(!isOS ? [{name:'other', payload:'other.itb', sha256:sha}, {name:'esos',payload:'esos.itb',sha256:'b'.repeat(64)}] : [])]}],
      payload_metadata:[{partition:part,sha256:sha,content:{size:80,version:isOS?'Debian 13':'OpenSBI 1.6'}}],
      ...(!isOS ? {ec:{member:'ec.bin', size:256, sha256:'e'.repeat(64), version_text:'V00.24'}, firmware_versions:[
        {name:'OpenSBI',member:file,sha256:sha,version:18,cab_digests:[cab]},
        {name:'ESOS',member:'esos.itb',sha256:'b'.repeat(64),version:13},
        {name:'EC',member:'ec.bin',sha256:'e'.repeat(64),version:36,cab_digests:['d'.repeat(64)]},
      ]} : {})}}}});
    await drain();
  }
  const view=h.get('fl-image-information'), [nor, ec, disk]=view.children;
  const norRows=nor.children.at(-1).children.at(-1).children;
  assert.match(norRows[1].textContent,/fw_dynamic.itb.*80 B.*OpenSBI 1.6.*CAB 版本 18/);
  assert.match(norRows[1].children[2].children.at(-1).textContent,/^详细信息.*CAB SHA-256c{64}/);
  assert.doesNotMatch(norRows[2].textContent,/CAB/);
  assert.match(norRows[3].textContent,/esos.itb.*发布版本号 13/);
  assert.match(ec.textContent,/^EC.*ec.bin.*V00.24.*CAB 版本 36/);
  assert.match(disk.textContent,/^系统盘（OS）.*rootfs.ext4.*80 B.*Debian 13/);
  assert.doesNotMatch(disk.textContent,/CAB/);
  h.get('fl-firmware').value=''; h.get('fl-firmware').emit('change');
  assert.doesNotMatch(view.textContent,/OpenSBI|CAB 版本|ec.bin/);
});

test('a mixed OS package offers only its SPI NOR table as the optional firmware', async () => {
  const h = harness(), os = {id:'mixed-os', name:'Buildroot-K3.zip'};
  h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities, image_preparation_supported:true});
  await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.get('fl-cache').click(); h.chooseImage(os); await drain();
  const table = (name, format, payload) => ({name, format, selected:true,
    partitions:[{name:'bootinfo', offset:0, size:1024, payload, available:true}]});
  const catalogue = [table('partition_4M.json','mtd','factory/bootinfo_spinor.bin'),
    table('partition_64M.json','mtd','factory/bootinfo_spinand.bin'),
    table('partition_universal.json','gpt','rootfs.ext4')];
  h.take('/api/image-prepare').resolve({task:{id:'prep-mixed', state:'completed',
    result:{preparation:{catalogue}}}});
  await drain();
  const select = h.get('fl-firmware');
  assert.deepEqual(Array.from(select.children, row=>row.value).filter(v=>v.startsWith('table:')), ['table:partition_4M.json']);
  select.value='table:partition_4M.json'; select.emit('change');
  h.get('fl-plan').click();
  const request = h.take('/api/flash-plan');
  assert.equal(request.payload.artifact_id, os.id);
  assert.equal(request.payload.firmware_table, 'partition_4M.json');
  assert.equal(request.payload.firmware_artifact_id, undefined);
});

test('table choice excludes SD media and binds the selected layout revision to the firmware slot', async () => {
  const h=harness(), fw={id:'table-fw',name:'Firmware-K1.tar.gz'}, os={id:'table-os',name:'OS-K1.tar.gz',firmware:fw};
  h.api.open(board);h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true,chip:'k1'});
  await drain();h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.get('fl-cache').click();h.chooseImage(os);await drain();
  const part={name:'bootinfo',offset:0,size:1024,payload_size:80,available:true};
  for(let i=0;i<2;i++){
    const r=h.take('/api/image-prepare'), firmware=r.payload.id===fw.id;
    const table=(name,format,selected)=>({name,format,selected,partitions:[part]});
    const catalogue=firmware?[table('partition_nor.json','mtd',true)]:[table('partition_4M.json','mtd',false),
      table('partition_flash.json','gpt',false),table('partition_universal.json','gpt',true)];
    r.resolve({task:{id:'prep-'+i,state:'completed',result:{preparation:{layout_version:1,chip_families:['k1'],catalogue}}}});await drain();
  }
  const view=h.get('fl-image-information');
  assert.match(view.textContent,/镜像分区.*包内载荷/);assert.doesNotMatch(view.textContent,/partition_flash/);
  const tablePicker = () => view.children[0].children.find(x=>x.tagName==='label').children.find(x=>x.tagName==='select');
  const select=tablePicker();
  select.value='1';select.emit('change');
  const r=h.take('/api/image-workspace');
  assert.deepEqual([r.payload.id,r.payload.table_id,r.payload.table,r.payload.path],[fw.id,os.id,'partition_4M.json','partition_nor.json']);
  r.resolve({task:{id:'revised',state:'completed',result:{artifact:{id:'fw-revised',name:'Firmware [partition_4M.json].directory'}}}});
  await drain();assert.equal(h.get('fl-firmware').value,'fw-revised');assert.equal(h.get('fl-artifact').value,os.id);
  h.take('/api/image-prepare').resolve({task:{id:'prep-revised',state:'completed',result:{preparation:{
    layout_version:1,table_choice:{name:'partition_4M.json',destination:'partition_nor.json',original_id:fw.id},
    catalogue:[{name:'partition_nor.json',format:'mtd',selected:true,partitions:[part]}]}}}});
  await drain();
  const picker=tablePicker();
  assert.equal(picker.children[0].textContent,'partition_4M.json');
  picker.value='1';picker.emit('change');assert.equal(h.get('fl-firmware').value,fw.id);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.url==='/api/image-workspace'),false);
});

test('a delayed table revision cannot replace the cache selection or report failure on the next board', async () => {
  for (const failed of [false, true]) {
    const h = harness(), source = {id:'layout-source', name:'Buildroot.zip'};
    h.api.open(board);
    h.take('/api/flash-capabilities').resolve({...capabilities,image_preparation_supported:true});
    await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.get('fl-cache').click(); h.chooseImage(source); await drain();
    const tables = ['partition_universal.json','partition_alt.json'].map((name,i) =>
      ({name,format:'gpt',selected:i === 0,partitions:[{name:'rootfs'}]}));
    h.take('/api/image-prepare').resolve({task:{id:'prepared',state:'completed',result:{preparation:{catalogue:tables}}}});
    await drain();
    const picker = h.get('fl-image-information').children[0].children.find(n=>n.tagName==='label').children.find(n=>n.tagName==='select');
    picker.value = '1'; picker.emit('change');
    const request = h.take('/api/image-workspace');
    h.api.open({key:'next-board', serial:'SN-2'});
    h.take('/api/flash-capabilities').resolve(capabilities);
    await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const before = [h.get('fl-artifact').value, h.get('fl-status').textContent];
    request.resolve(failed ? {error:'obsolete revision'} : {task:{id:'late-revision',state:'completed',
      result:{artifact:{id:'obsolete-revision',name:'obsolete.directory'}}}});
    await drain();
    assert.deepEqual([h.get('fl-artifact').value, h.get('fl-status').textContent],before);
    assert.equal(h.requests.some(r => ['/api/task-start','/api/flash-selection','/api/flash-plan'].includes(r.url)),false);
  }
});

test('readback can be skipped explicitly without cancelling or restarting the original task', async () => {
  const h=harness(),target={target_id:'skip-usb',target_generation:'original-loader'};
  const current={id:'skip-task',kind:'flash',state:'running',progress:{phase:'verifying-system',done:10,total:32},
    flash_targets:[{target_id:target.target_id,generation:target.target_generation}],flash:{can_skip_verification:true}};
  h.api.open(target,current);await drain();
  assert.equal(h.get('fl-skip-verify').hidden,false);assert.equal(h.get('fl-skip-verify').disabled,false);
  h.get('fl-skip-verify').click();const request=h.take('/api/flash-selection');
  assert.equal(request.payload.id,current.id);assert.equal(request.payload.action,'skip-verification');
  assert.equal(request.payload.target_generation,'original-loader');assert.equal(h.get('fl-skip-verify').disabled,true);
  request.resolve({task:{...current,flash:{...current.flash,verify_skip_requested:true}}});await drain();
  assert.equal(h.get('fl-skip-verify').disabled,true);
  const poll=[...h.timers.values()][0];poll();await drain();
  h.take('/api/task?id=').resolve({task:{...current,state:'completed',result:{write_result:'completed',verify_result:'skipped'}}});await drain();
  assert.equal(h.get('fl-skip-verify').hidden,true);assert.match(h.get('fl-results').textContent,/用户跳过，校验未完成/);
  assert.equal(h.requests.some(r=>r.url==='/api/task-cancel'||r.url==='/api/task-start'),false);
  const writing=harness();writing.api.open({...target},{...current,progress:{phase:'writing'}});await drain();
  assert.equal(writing.get('fl-skip-verify').hidden,true);
});

test('a lost readback skip response follows the accepted change on the same task', async () => {
  const h = harness(), target = {target_id:'skip-usb',target_generation:'original-loader'};
  const running = {id:'skip-task',kind:'flash',state:'running',progress:{phase:'verifying-system'},
    flash_targets:[{target_id:target.target_id,generation:target.target_generation}],flash:{can_skip_verification:true}};
  h.api.open(target,running); await drain();
  h.get('fl-skip-verify').click();
  h.take('/api/flash-selection').reject(new Error('lost response')); await drain();
  const lookup = h.take('/api/task?id=skip-task');
  const query = new URL(lookup.url,'http://test').searchParams;
  assert.equal(query.get('target_id'), target.target_id);
  lookup.resolve({task:{...running,flash:{...running.flash,verify_skip_requested:true}}}); await drain();
  assert.equal(h.get('fl-skip-verify').disabled,true);
  assert.equal(h.requests.some(r => r.url === '/api/flash-selection' || r.url === '/api/task-cancel'),false);
});

test('late cancel and skip acknowledgements cannot reopen a task after the final USB poll', async () => {
  for (const skip of [false,true]) {
    const storage = new Map(), h = harness(storage), target = {...scopedUSB};
    const running = {id:'usb-write',kind:'flash',state:'running',request_id:'request',
      flash_targets:[{target_id:target.target_id,generation:target.target_generation}],
      progress:{phase:skip ? 'verifying-system' : 'checking-image'},
      flash:{attempt_id:'usb-write',request_serial:target.serial,can_skip_verification:skip}};
    h.api.open(target,running); await drain();
    const action = h.get(skip ? 'fl-skip-verify' : 'fl-cancel');
    const path = skip ? '/api/flash-selection' : '/api/task-cancel';
    action.click(); action.click();
    const delayed = h.take(path);
    assert.equal(delayed.payload.id,running.id);
    assert.equal(h.paths.filter(url => url === path).length,1);
    const poll = [...h.timers.values()][0]; h.timers.clear(); poll(); await drain();
    const ack = {...running,cancel_requested:!skip,flash:{...running.flash,verify_skip_requested:skip}};
    h.take('/api/task?id=usb-write').resolve({task:{...ack,state:skip ? 'completed' : 'cancelled',
      flash:{...ack.flash,recovery_required:!skip,cleanup_confirmed:skip},
      result:skip ? {write_result:'completed',verify_result:'skipped'} : {write_result:'not-started'}}});
    await drain();
    const label = skip ? /已完成/ : /已取消/;
    assert.match(h.get('fl-task-id').textContent,label);
    delayed.resolve({task:ack}); await drain();
    assert.match(h.get('fl-task-id').textContent,label);
    assert.equal(h.get('fl-recovery-field').hidden,skip);
    assert.equal(storage.has('decklab-flash-task:' + target.target_id),!skip);
    assert.ok(!h.paths.includes('/api/flash-recovery') && !h.paths.includes('/api/task-start'));
  }
});

test('an older poll for the same task cannot undo acknowledged skip verification', async () => {
  const h = harness(), target = {target_id:'skip-usb',target_generation:'original-loader'};
  const verifying = {id:'skip-task',kind:'flash',state:'running',progress:{phase:'verifying-system',done:10,total:32},
    flash_targets:[{target_id:target.target_id,generation:target.target_generation}],flash:{can_skip_verification:true}};
  h.api.open(target,verifying); await drain();
  const firstPoll = [...h.timers.values()][0]; firstPoll(); await drain();
  const oldRead = h.take('/api/task?id=');
  h.get('fl-skip-verify').click();
  const request = h.take('/api/flash-selection');
  request.resolve({task:{...verifying,flash:{...verifying.flash,verify_skip_requested:true}}}); await drain();
  assert.equal(h.get('fl-skip-verify').disabled,true);

  oldRead.resolve({task:verifying}); await drain();
  assert.equal(h.get('fl-skip-verify').disabled,true);
  h.get('fl-skip-verify').click();
  assert.equal(h.requests.some(r=>r.url === '/api/flash-selection'),false);
  const latestPoll = [...h.timers.values()][0]; latestPoll(); await drain();
  h.take('/api/task?id=').resolve({task:{...verifying,state:'completed',result:{write_result:'completed',verify_result:'skipped'}}}); await drain();
  assert.match(h.get('fl-results').textContent,/用户跳过，校验未完成/);
});

test('USB identity can be followed by a card scan even when inspection reports only verify support', async () => {
  const h=harness();
  await openCardTarget(h,'k3',true,[{verify:true}]);
  assert.equal(h.get('fl-target-storage').value,'');
  assert.equal(h.get('fl-target-storage').textContent.includes('undefined'),false);
  h.get('fl-use-boot-card').click();
  assert.equal(h.get('fl-card-scan').disabled,false);
});

async function openCardTarget(h, chip, supported = true, storages = capabilities.storages) {
  const rom = {target_id:'download-only', target_generation:'bootrom', serial:'', mode:'bootrom', chip,
    present:true, usb:{port_path:[1,5]}, eeprom_identity_supported:true, eeprom_identity_write_supported:false};
  h.api.open(rom);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:rom, capabilities:{...rom, supported:false,
    reason:'board-identity-read-required'}}); await drain();
  assert.equal(h.get('fl-purpose').hidden, true);
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  const loader = {...rom, mode:'loader', target_generation:'loader', serial:'TEST-MEDIA'};
  read.resolve({task:{id:'eeprom', state:'completed', result:{...loader, operation:'eeprom-read', mac:'02:01:02:03:04:05',
    previous_usb_endpoint:'1.5', previous_target_generation:'bootrom'}}}); await drain();
  const caps = {...capabilities, ...loader, storages, board_serial:loader.serial, binding_revision:1,
    storage_inventory_only:true, storage_inventory_supported:true, reset_after_supported:true,
    ...supported && {removable_media_supported:true, removable_media_kinds:chip==='k1'?['sd']:['sd','usb']}};
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation, loader.target_generation);
  probe.resolve({target:loader, capabilities:caps}); await drain();
  assert.equal(h.get('fl-purpose').hidden, !supported);
  return {loader,caps};
}

function cardPreview(preview,loader,media,pkg) {
  return {...preview.payload,board_serial:loader.serial,id:'preview',ready:true,write_layout:true,image_type:'card',artifact:pkg,
    physical_storage:media.id,media,total_bytes:512,writes:[{storage:media.id,target:media.id,partition:'bootfs',size:512,
      write_size:512,write_sha256:'7'.repeat(64)}]};
}

function cardCompletion(start,plan) {
  const {target_id,target_generation,board_serial,mode,media}=plan;
  const verified_bytes=plan.verify==='none' ? 0 : 512;
  return {kind:'flash',id:'written',request_id:start.payload.request_id,state:'completed',
    flash:{plan,request_serial:board_serial,target_id,target_generation},result:{write_result:'completed',verify_result:verified_bytes?'verified':'not-requested',
      plan_id:plan.id,written_bytes:512,verified_bytes,boot_result:'not-requested',media_result:{mode,media,written_bytes:512,verified_bytes,
        board_serial,target_generation,artifact_sha256:plan.artifact.sha256}}};
}

async function scanCards(h, chip, mode, change = {}, verify = 'none') {
  const {loader,caps} = await openCardTarget(h,chip);
  h.get('fl-use-'+mode).click();
  assert.equal(h.get('flash-dialog').dataset.purpose,mode);
  assert.equal(h.get('fl-purpose').textContent.includes('首次查找前'), chip === 'k3');
  assert.equal(h.get('fl-confirm-options').hidden,false);
  assert.equal(h.get('fl-verify').value,'none');
  if(verify !== 'none'){
    h.get('fl-verify').value=verify;
    h.get('fl-verify').emit('change');
  }
  const pkg = {...artifact,name:'full-package.zip'};
  h.get('fl-cache').click(); h.chooseImage(pkg); await drain();
  assert.equal(h.get('fl-plan').disabled,true);
  assert.equal(h.requests.some(r => r.url==='/api/task-start'),false);
  h.get('fl-card-scan').click();
  const read = h.take('/api/task-start');
  assert.equal(read.payload.removable,true);
  assert.equal(read.payload.read_system,true);
  assert.equal(read.payload.inventory_only,true);
  assert.equal(read.payload.temporary_snapshot,undefined);
  const fresh = {...loader,target_generation:'fresh'};
  const sd={kind:'sd',id:'mmc:0',media_id:'a'.repeat(64),sector_size:512,capacity_verified:true,size:8*1024**3};
  const usb={...sd,kind:'usb',id:'usb:1',media_id:'b'.repeat(64),usb_hint:'1209:7abc/9Ab1'};
  const inv={removable:true, read_only:true,full_backup:false,board_serial:loader.serial,
    target_generation:fresh.target_generation,media:chip==='k1'?[sd]:[sd,usb],...change};
  read.resolve({task:{id:'removable',state:'completed',kind:'flash',request_id:read.payload.request_id,
    result:{target_generation:fresh.target_generation,storage_inventory:inv},flash:{operation:'storage-inventory',
    target_id:loader.target_id,request_serial:loader.serial,removable:true,storage_inventory_only:true,write_result:'not-started',storage_inventory:inv}}}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[fresh]}); await drain();
  h.take('/api/flash-capabilities?target_id=').resolve({...caps,...fresh,removable_media:inv}); await drain();
  assert.equal(h.get('fl-plan').disabled,true,'never preselect a removable disk');
  assert.equal(h.get('fl-verify').value,verify,'finding media must preserve the card readback option');
  return {loader:fresh,sd,usb,pkg};
}

test('finding SD cards and USB drives preserves an explicit readback selection',async () => {
  for (const chip of ['k1','k3']) for (const verify of ['if-supported','required']) {
    const h=harness();
    const {sd,usb}=await scanCards(h,chip,'production-card',{},verify);
    h.get(chip==='k1'?'fl-card-mmc-0':'fl-card-usb-1').click();
    h.get('fl-plan').click();
    const {payload}=h.take('/api/flash-plan');
    assert.equal(payload.verify,verify);
    assert.equal(payload.media_id,chip==='k1'?sd.media_id:usb.media_id);
  }
});

test('card readback starts off and never changes saved board write options',async () => {
  for (const chip of ['k1','k3']) {
    const key='decklab.flash-options.v1', saved=JSON.stringify({verify:'required',reset_after:true});
    const storage=new Map([[key,saved]]),h=harness(storage);
    const {loader,sd,pkg}=await scanCards(h,chip,'boot-card');
    assert.equal(h.get('fl-verify').value,'none');
    h.get('fl-verify').value='if-supported';
    h.get('fl-verify').emit('change');
    h.get('fl-card-mmc-0').click();
    assert.equal(h.get('fl-verify').value,'if-supported');
    h.get('fl-plan').click();
    const preview=h.take('/api/flash-plan');
    assert.equal(preview.payload.verify,'if-supported');
    assert.equal(preview.payload.reset_after,undefined);
    preview.resolve({plan:{...cardPreview(preview,loader,sd,pkg),verify:'none'}}); await drain();
    assert.ok(h.get('fl-start').disabled || h.get('flash-dialog').dataset.stage!=='review');
    h.get('fl-use-board').click();
    assert.equal(h.get('fl-verify').value,'required');
    assert.equal(h.get('fl-reset-after').checked,true);
    h.get('fl-use-production-card').click();
    assert.equal(h.get('fl-verify').value,'none');
    assert.equal(storage.get(key),saved);
    assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  }
});

test('a USB-only BootROM target can make a boot or production card without selecting an installed disk',async () => {
  for (const chip of ['k1','k3']) for (const mode of ['boot-card','production-card']) {
    const h=harness(), {loader,sd,usb,pkg}=await scanCards(h,chip,mode);
    const media=chip==='k1'?sd:usb;
    if(chip==='k3') assert.match(h.get('fl-card-usb-1').textContent,/1209:7abc.*9Ab1/);
    h.get('fl-card-'+media.id.replace(':','-')).click();
    assert.equal(h.get('fl-plan').disabled,false);
    h.get('fl-plan').click();
    const preview=h.take('/api/flash-plan');
    assert.deepEqual(preview.payload,{actor:'web',target_id:loader.target_id,target_generation:loader.target_generation,serial:loader.serial,
      request_id:preview.payload.request_id,binding_revision:1,artifact_id:pkg.id,mode,media_id:media.media_id,
      target_storage:media.id,verify:'none'});
    const plan=cardPreview(preview,loader,media,pkg);
    preview.resolve({plan}); await drain();
    assert.ok(h.get('fl-preview').textContent.includes(media.media_id));
    assert.equal(h.get('fl-preview').textContent.includes('自动覆盖板内系统'), mode==='production-card');
    if(chip==='k3') assert.match(h.get('fl-preview').textContent,/1209:7abc.*9Ab1/);
    assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
    h.get('fl-start').click();
    const start=h.take('/api/task-start');
    assert.equal(start.payload.kind,'flash');
    assert.equal(start.payload.plan_id,plan.id);
    assert.equal(start.payload.retain_backup,undefined);
    assert.equal(start.payload.temporary_snapshot,undefined);
    start.resolve({task:cardCompletion(start,plan)});
    await drain();
    assert.match(h.get('fl-results').textContent,/未回读/);
    assert.doesNotMatch(h.get('fl-results').textContent,/已回读校验|校验通过/);
    if(chip==='k3') assert.match(h.get('fl-results').textContent,/1209:7abc.*9Ab1/);
  }
});

test('a USB preview cannot change the inspected drive label, slot or capacity',async()=>{
  for(const changed of [{usb_hint:'1209:7abc/0001'},{usb_hint:'1209:7abc/private-device'},{usb_hint:undefined},
    {id:'usb:2'},{size:16*1024**3}]) {
    const h=harness(), {loader,usb,pkg}=await scanCards(h,'k3','boot-card');
    h.get('fl-card-usb-1').click();
    h.get('fl-plan').click();
    const preview=h.take('/api/flash-plan');
    const plan=cardPreview(preview,loader,{...usb,...changed},pkg);
    preview.resolve({plan}); await drain();
    assert.ok(h.get('fl-start').disabled || h.get('flash-dialog').dataset.stage!=='review',JSON.stringify(changed));
    assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  }
});

async function restoreUSBCard(task, loader, request, write, supported=true) {
  const storage=new Map([['decklab-flash-task:'+loader.target_id,(write?'write/':'')+request]]);
  const h=harness(storage);
  // The no-device entry discovers the single target, just like a page reload.
  h.api.open(null,null,'usb','normal');
  h.take('/api/flash-discover').resolve({targets:[{...loader,supported:true}]}); await drain();
  const lookup=h.take('/api/task?request_id=');
  assert.ok(lookup.url.includes(request));
  lookup.resolve({task});await drain();
  if(h.requests.some(row=>row.url.startsWith('/api/flash-capabilities'))) {
    h.take('/api/flash-capabilities').resolve({...capabilities,...loader,supported:true,
      board_serial:loader.serial,removable_media_supported:supported,removable_media_kinds:['sd','usb'],
      removable_media:{board_serial:loader.serial,target_generation:loader.target_generation,removable:true,
        read_only:true,full_backup:false,media:task.result?.plan?.media?[task.result.plan.media]:[]}});
    await drain();
  }
  assert.equal(h.requests.some(row=>row.url==='/api/flash-plan'||row.url==='/api/task-start'),false);
  return h;
}

test('no-UART entry resumes a lost card preview only by matching request, target and intent',async()=>{
  const h=harness(), {loader,sd,pkg}=await scanCards(h,'k3','boot-card');
  h.get('fl-card-mmc-0').click();h.get('fl-plan').click();
  const preview=h.take('/api/flash-plan'),plan=cardPreview(preview,loader,sd,pkg);
  const request=preview.payload.request_id;
  preview.reject(new Error('lost response'));await drain();
  const receipt={id:'preview-id',request_id:request,kind:'flash-preview',state:'completed',updated:Date.now()/1000,
    flash:{request_serial:loader.serial,target_id:loader.target_id,target_generation:loader.target_generation,
      request_id:request,preview_intent:preview.payload,preview_source:pkg},result:{plan}};
  const restored=await restoreUSBCard(receipt,loader,request,false);
  assert.equal(restored.get('fl-start').disabled,false);
  assert.equal(restored.get('flash-dialog').dataset.purpose,'boot-card');
  for(const mutation of [
    r=>{r.request_id='other';},r=>{r.flash.request_id='other';},r=>{r.flash.request_serial='elsewhere';},
    r=>{r.flash.target_generation='different';},r=>{r.flash.preview_intent.artifact_id='other';},
    r=>{r.flash.preview_intent.media_id='c'.repeat(64);},r=>{r.flash.preview_intent.target_storage='usb:1';},
    r=>{r.flash.preview_intent.verify='required';},r=>{r.result.plan.verify='required';},
    r=>{r.result.plan.target_generation='old';},r=>{r.flash.preview_intent=undefined;}
  ]) {
    const wrong=structuredClone(receipt);mutation(wrong);
    const bad=await restoreUSBCard(wrong,loader,request,false);
    assert.ok(bad.get('fl-start').disabled || bad.get('flash-dialog').dataset.stage!=='review',mutation.toString());
  }
  const legacy=await restoreUSBCard(receipt,loader,request,false,false);
  assert.ok(legacy.get('fl-start').disabled || legacy.get('flash-dialog').dataset.stage!=='review');
  restored.get('fl-start').click();
  const start=restored.take('/api/task-start');
  assert.equal(start.payload.plan_id,plan.id);
  const result=cardCompletion(start,plan);
  start.reject(new Error('lost acknowledgement'));await drain();
  const write=start.payload.request_id;
  const complete=await restoreUSBCard(result,loader,write,true);
  assert.match(complete.get('fl-results').textContent,/未回读/);
  for(const mutation of [r=>{r.request_id='other';},r=>{r.flash.request_serial='other';},
    r=>{r.flash.target_generation='different';},r=>{r.result.plan_id='wrong';}]) {
    const wrong=structuredClone(result);mutation(wrong);
    const bad=await restoreUSBCard(wrong,loader,write,true);
    assert.doesNotMatch(bad.get('fl-results').textContent,/已回读校验/);
  }
});

test('only boot cards accept plain disk images and card mode cannot mix in a firmware companion', async () => {
  const h = harness();
  await scanCards(h, 'k3', 'production-card');
  const input = h.get('fl-files');
  assert.equal(!!input.multiple, false);
  input.files = [{name:'os.zip',size:128}, {name:'os-firmware.zip',size:128}];
  input.emit('change'); await drain();
  assert.match(h.get('fl-status').textContent, /制卡.*一份/);
  assert.ok(!h.requests.some(r => r.url === '/api/artifact-create'));
  h.get('fl-card-usb-1').click();
  for (const suffix of ['.img', '.img.gz']) {
    h.get('fl-cache').click();
    h.chooseImage({...artifact,id:'disk'+suffix,name:'card'+suffix}); await drain();
    assert.equal(h.get('fl-plan').disabled,true);
    assert.match(h.get('fl-status').textContent, /完整镜像包/);
  }
  h.get('fl-use-boot-card').click();
  assert.equal(h.get('fl-plan').disabled,true);
  h.get('fl-card-mmc-0').click();
  assert.equal(h.get('fl-plan').disabled,false);
  h.get('fl-plan').click();
  const request = h.take('/api/flash-plan').payload;
  assert.equal(request.mode,'boot-card');
  assert.equal(request.target_storage,'mmc:0');
  assert.equal(request.artifact_id,'disk.img.gz');
  assert.equal(request.firmware_artifact_id,undefined);
});

async function submitProductionCard(verify='required') {
  const h=harness(),{loader,usb,pkg}=await scanCards(h,'k3','production-card');
  h.get('fl-verify').value=verify;
  h.get('fl-verify').emit('change');
  h.get('fl-card-usb-1').click();
  h.get('fl-plan').click();
  const preview=h.take('/api/flash-plan'),plan=cardPreview(preview,loader,usb,pkg);
  assert.equal(plan.verify,verify);
  preview.resolve({plan}); await drain();
  h.get('fl-start').click();
  const submit=h.take('/api/task-start');
  return {h,submit,plan,task:cardCompletion(submit,plan)};
}

test('lost card acknowledgment only recovers the matching write, never resubmits it',async () => {
  const {h,submit,task}=await submitProductionCard();
  submit.reject(new Error('lost receipt'));await drain();
  for (const mismatch of [{request_serial:'OTHER'}, {target_id:'other'}, {target_generation:'old'},
      {plan_id:'other'}, ...[{mode:'boot-card'}, {board_serial:'OTHER'}, {target_id:'other'}, {target_generation:'old'},
      {target_storage:'mmc:0'}, {verify:'skip'}, {verify:'none'}, {verify:'if-supported'}, {total_bytes:1024}, {artifact:{...task.flash.plan.artifact,sha256:'f'.repeat(64)}}]
        .map(fields=>({plan:{...task.flash.plan,...fields}}))]) {
    assert.equal(h.get('fl-recover').hidden,false);
    h.get('fl-recover').click();
    const check=h.take('/api/task?request_id=');
    assert.ok(check.url.includes(submit.payload.request_id));
    check.resolve({task:{...task,flash:{...task.flash,...mismatch}}});await drain();
    assert.doesNotMatch(h.get('fl-results').textContent,/已回读校验/);
    assert.match(h.get('fl-status').textContent,/不匹配/);
  }
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task});await drain();
  assert.match(h.get('fl-results').textContent,/已回读校验/);
  assert.equal(h.requests.some(r=>['/api/task-start','/api/flash-plan'].includes(r.url)),false);
});

test('failed readback identifies the intended card without claiming completed media or offering to boot it',async () => {
  for (const change of ['none','unbound','wrong-drive','wrong-plan','old-connection','result-conflict']) {
    const {h,submit,task,plan}=await submitProductionCard();
    task.state='failed';
    task.error='制卡回读校验未通过。请勿使用此介质启动或量产。';
    const success=task.result;
    task.result={plan_id:plan.id,write_result:'completed',verify_result:'failed'};
    if(change==='unbound') delete task.flash.plan;
    if(change==='wrong-drive') task.flash.plan={...plan,target_storage:'usb:2'};
    if(change==='wrong-plan') task.result.plan_id='other';
    if(change==='old-connection') task.flash.target_generation='previous';
    if(change==='result-conflict') task.result.media_result=success.media_result;
    submit.resolve({task});await drain();
    const shown=h.get('fl-results').textContent;
    if(change==='none') assert.match(shown,/原计划介质.*U 盘 1.*9Ab1.*usb:1.*bbbbbbbb/);
    else assert.doesNotMatch(shown,/原计划介质|usb:1/);
    assert.doesNotMatch(shown,/启动提示|已回读校验|校验通过|制作量产卡/);
    assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  }
});

test('card receipts keep write and verification counts separate and reject unexpected readback policies',async () => {
  for (const verify of ['none','if-supported','required']) {
    for (const fault of ['ok','short','wrong-verify','wrong-count','missing-count','legacy']) {
      const {h,submit,task}=await submitProductionCard(verify);
      const result=task.result;
      if (fault==='short') result.media_result.written_bytes=1;
      if (fault==='wrong-verify') result.verify_result=verify==='none'?'verified':'not-requested';
      if (fault==='wrong-count') result.verified_bytes=verify==='none'?512:0;
      if (fault==='missing-count') delete result.media_result.verified_bytes;
      if (fault==='legacy') delete result.media_result.written_bytes;
      submit.resolve({task});await drain();
      const display=h.get('fl-results').textContent;
      if (fault==='ok' || fault==='legacy' && verify!=='none') assert.match(display,verify==='none'?/未回读/:/已回读校验/);
      else assert.match(display,/制卡结果待核实/);
    }
  }
});

test('card completion needs the reviewed medium, board, source, byte count and required readback',async () => {
  for (const fault of [{board_serial:'OTHER'}, {target_generation:'old'}, {mode:'boot-card'}, {artifact_sha256:'0'.repeat(64)},
    {verified_bytes:1024}, {media:{}}, null, 'skip', 'short', 'reset']) {
    const {h,submit,task}=await submitProductionCard(),result=task.result;
    if (!fault) delete result.media_result;
    else if (fault==='skip') result.verify_result='skipped';
    else if (fault==='short') result.written_bytes=1;
    else if (fault==='reset') result.boot_result='completed';
    else Object.assign(result.media_result,fault);
    submit.resolve({task});await drain();
    assert.doesNotMatch(h.get('fl-results').textContent,/已回读校验|校验通过/);
    assert.match(h.get('fl-results').textContent,/制卡结果待核实/);
    assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  }
});

test('an old executor, a stale inventory and a mismatched card never enable a write',async () => {
  const old=harness();
  await openCardTarget(old,'k3',false);
  for (const bad of [{target_generation:'old'}, {board_serial:'other'}, {media:[]}, {full_backup:true}]) {
    const h=harness();
    await scanCards(h,'k3','boot-card',bad);
    assert.equal(h.get('fl-plan').disabled,true);
    assert.doesNotMatch(h.get('fl-purpose').textContent,/mmc:0/);
  }
  const h=harness();
  const {loader,sd,usb}=await scanCards(h,'k3','production-card');
  h.get('fl-card-mmc-0').click();
  h.get('fl-plan').click();
  const preview=h.take('/api/flash-plan');
  preview.resolve({plan:{...preview.payload,id:'changed',board_serial:loader.serial,media:usb,
    physical_storage:sd.id,ready:true,write_layout:true,writes:[{storage:sd.id,size:512}]}});
  await drain();
  assert.match(h.get('fl-status').textContent,/介质/);
  assert.ok(h.get('fl-start').hidden || h.get('fl-start').disabled);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('full package is directly previewed without opening or submitting storage backup', async () => {
  const h=harness(),pkg={id:'full-firmware',name:'Firmware.tar.gz',size:1024};
  h.api.open({target_id:'direct-full',target_generation:'direct-generation'});
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({capabilities:{...capabilities,nor_workspace_supported:true,
    storage_inventory_supported:true,reset_after_supported:true,modes:['full','partitions']}});await drain();
  assert.equal(h.get('fl-mode').value,'full');assert.equal(h.get('fl-storage-details').open,false);
  h.get('fl-cache').click();h.chooseImage(pkg);assert.equal(h.get('fl-plan').disabled,false);
  h.get('fl-plan').click();const preview=h.take('/api/flash-plan');assert.equal(preview.payload.mode,'full');
  assert.equal(preview.payload.artifact_id,pkg.id);assert.deepEqual(preview.payload.selections,[]);
  preview.resolve({plan:{id:'direct-full-plan',writes:[{storage:'active',partition:'fsbl',size:32}]}});await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-start').click();const start=h.take('/api/task-start');
  assert.equal(start.payload.kind,'flash');assert.equal(start.payload.plan_id,'direct-full-plan');
  assert.equal(h.requests.some(r=>r.payload && r.payload.kind==='nor-backup'),false);
});

test('async preview displays actual extraction progress and only returns a reviewed plan', async () => {
  const h=harness();await open(h);
  h.get('fl-plan').click();const submitted=h.take('/api/flash-plan');assert.ok(submitted.payload.request_id);
  assert.match(h.get('fl-progress-text').textContent,/核对上传/);
  submitted.resolve({task:{id:'preview-task',kind:'flash-preview',state:'running',progress:{phase:'expanding-image',done:8,total:32}}},202);await drain();
  assert.match(h.get('fl-progress-text').textContent,/解压镜像.*25%/);
  assert.equal(h.get('fl-start').disabled,true);assert.equal(h.get('fl-cancel').textContent,'取消预览');
  h.take('/api/task?id=preview-task').resolve({task:{id:'preview-task',state:'completed',result:{plan:{id:'preview-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}}});await drain();
  assert.equal(h.get('fl-start').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('a completed preview without a result explains why writing is unavailable', async () => {
  const h = harness(); await open(h);
  h.get('fl-plan').click();
  const submitted = h.take('/api/flash-plan');
  submitted.resolve({task:{id:'empty-preview', kind:'flash-preview', state:'running',
    request_id:submitted.payload.request_id}}, 202);
  await drain();
  h.take('/api/task?id=empty-preview').resolve({task:{id:'empty-preview', kind:'flash-preview', state:'completed',
    request_id:submitted.payload.request_id}});
  await drain();
  assert.match(h.get('fl-status').textContent, /缺少写入范围/);
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-start').click();
  assert.equal(h.requests.length, 0);
});

test('cancel during asynchronous extraction cancels only the preview task', async () => {
  const storage=new Map(), h=harness(storage);await open(h);h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({task:{id:'cancel-preview',state:'running',progress:{phase:'expanding-image',done:1,total:32}}},202);await drain();
  h.get('fl-cancel').click();const cancel=h.take('/api/task-cancel');assert.equal(cancel.payload.id,'cancel-preview');cancel.resolve({ok:true});
  h.take('/api/task?id=cancel-preview').resolve({task:{id:'cancel-preview',state:'cancelled',error:'task cancelled'}});await drain();
  assert.equal(h.get('fl-status').textContent, '预览已取消。');
  assert.equal(h.get('fl-task-status').textContent, '预览已取消。');
  assert.equal(h.get('fl-start').disabled,true);assert.equal(h.get('fl-plan').disabled,false);
  assert.equal(storage.has('decklab-flash-task:' + board.serial), false);
  h.get('fl-cache').click();
  h.chooseImage({id:'new-source', name:'next.tar.gz', size:512});
  assert.equal(h.get('fl-artifact').value, 'new-source');
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('pending preview cancellation is sent once and a late rejection leaves the next board untouched', async () => {
  const h = harness();
  await open(h);
  h.get('fl-plan').click();
  const preview = {id:'old-preview', state:'running', progress:{phase:'expanding-image', done:1, total:32}};
  h.take('/api/flash-plan').resolve({task:preview}, 202);
  await drain();
  h.get('fl-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.deepEqual(cancel.payload, {id:preview.id});
  assert.equal(h.get('fl-cancel').disabled, true);
  h.get('fl-cancel').emit('click');
  assert.equal(h.requests.some(r => r.url === '/api/task-cancel'), false);
  h.api.open({key:'another-board', serial:'SN-2'}, null, false, 'ram');
  h.take('/api/flash-capabilities').resolve({...capabilities, ram_boot_supported:true});
  await drain();
  h.take('/api/tasks').resolve({tasks:[]});
  await drain();
  const status = h.get('fl-status').textContent;
  cancel.resolve({error:'cancel on the old target failed'}, 409);
  await drain();
  assert.equal(h.get('fl-status').textContent, status);
  assert.equal(h.get('fl-step-setup').getAttribute('aria-current'), 'step');
  assert.equal(h.get('fl-ram-boot').hidden, false);
  assert.equal(h.get('fl-cancel').hidden, true);
});

test('closing and reopening a busy preview keeps its original watcher and all stage estimates', async () => {
  const h=harness();await open(h);h.get('fl-plan').click();
  const current={id:'retained-preview',kind:'flash-preview',state:'running',progress:{phase:'expanding-image',done:8,total:32},
    flash:{preview_progress:{active:true,state:'running',sample_count:0,updated:Date.now()/1000,stages:[
      {phase:'checking-upload',state:'completed',elapsed_seconds:2,estimated_seconds:2},
      {phase:'checking-image-sha256',state:'completed',elapsed_seconds:2,estimated_seconds:2},
      {phase:'expanding-image',state:'running',elapsed_seconds:3,estimated_seconds:12},
      {phase:'checking-payloads',state:'pending',estimated_seconds:10},
      {phase:'checking-layout',state:'pending',estimated_seconds:5},
      {phase:'reading-payload-metadata',state:'pending',estimated_seconds:3}]}}};
  h.take('/api/flash-plan').resolve({task:current},202);await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'setup');
  assert.equal(h.get('fl-preview-overall').hidden,false);
  assert.equal(h.get('fl-preview-stages').children.length,6);
  assert.match(h.get('fl-overall-text').textContent,/整体预览进度.*初步估算剩余/);
  h.get('fl-close').click();h.api.open({...board});await drain();
  assert.equal(h.get('flash-dialog').open,true);
  assert.equal(h.requests.some(r=>r.url.startsWith('/api/tasks')||r.url.startsWith('/api/flash-capabilities')),false);
  assert.match(h.get('fl-task-id').textContent,/retained-preview/);
  h.take('/api/task?id=retained-preview').resolve({task:{...current,state:'completed',
    result:{plan:{id:'retained-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}}});await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'review');
  assert.equal(h.get('fl-preview-overall').hidden,true);
  assert.equal(h.get('fl-start').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
  h.get('fl-start').click();h.take('/api/task-start').resolve({task:{id:'next-write',kind:'flash',state:'running',progress:{phase:'writing',done:8,total:32}}});await drain();
  assert.equal(h.get('fl-preview-overall').hidden,true);
  assert.equal(h.get('fl-execution-title').textContent,'刷写与校验');
});

test('reopening the same board on a new serial connection rejects its old preview reply', async () => {
  const h = harness();
  const previous = {...board, connection_id:'previous-uart'};
  h.api.open(previous);
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/hardware').resolve({}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-plan').click();
  const oldPreview = h.take('/api/flash-plan');
  h.get('fl-close').click();
  h.api.open({...previous, connection_id:'replacement-uart'});
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/hardware').resolve({}); await drain();

  oldPreview.resolve({plan:{id:'previous-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}});
  await drain();
  assert.equal(h.get('flash-dialog').dataset.stage, 'setup');
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
});

test('an image workspace can return consecutive revisions but cannot replace a newer image choice', async () => {
  let applyRevision;
  const h = harness(undefined, {openImageWorkspace: (current, choose) => {
    assert.equal(current.id, artifact.id);
    applyRevision = choose;
  }});
  await open(h);
  h.get('fl-workspace').click();
  const revision = {...artifact, id:'revised-image'};
  applyRevision(revision);
  const next = {...revision, id:'another-revision'};
  applyRevision(next);
  assert.equal(h.get('fl-artifact').value, next.id);

  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  assert.throws(() => applyRevision({...next, id:'old-picker-result'}), /已变化/);
  assert.equal(h.get('fl-artifact').value, artifact.id);
});

test('page refresh recovers preview by saved request ID and restores its original image and intent', async () => {
  const storage=new Map(),h=harness(storage);await open(h);h.get('fl-plan').click();
  const submitted=h.take('/api/flash-plan');submitted.reject(new Error('lost response'));await drain();
  const fresh=harness(storage);fresh.api.open(board);
  fresh.take('/api/flash-capabilities').resolve(capabilities);await drain();
  const lookup=fresh.take('/api/task?request_id=');assert.ok(lookup.url.includes(submitted.payload.request_id));
  lookup.resolve({task:{id:'refresh-preview',kind:'flash-preview',state:'completed',updated:Date.now()/1000,
    flash:{preview_intent:{artifact_id:artifact.id,mode:'full',verify:'none',reset_after:true},preview_source:artifact},
    result:{plan:{id:'refresh-plan',verify:'none',reset_after:true,writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}}});await drain();
  assert.equal(fresh.get('fl-artifact').value,artifact.id);
  assert.equal(fresh.get('fl-verify').value,'none');assert.equal(fresh.get('fl-reset-after').checked,true);
  assert.equal(fresh.get('fl-start').disabled,false);
  assert.equal(fresh.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('recovered preview trims only redundant executor text and leaves the task untouched', async () => {
  const hint = '请核对镜像与目标盘的容量和扇区大小。';
  const generic = 'flashing executor reported failure';
  const diagnostic = '（诊断 abcdef012345）';
  for (const [error,expected,code] of [
    [hint+' '+generic+diagnostic,hint+diagnostic],
    [hint+' '+generic,hint],
    [generic+diagnostic,generic+diagnostic],
    [generic+diagnostic,generic+diagnostic,'image-invalid'],
    [generic+diagnostic,'无法核实板载 NOR 或分区布局，未开始刷写。请核对板卡和固件。只更新系统时，可选「仅刷系统盘」重新预览。'+diagnostic,'nor-storage-unavailable'],
    [generic+diagnostic,'无法核实 EC 固件适用的板型，未开始刷写。请核对板卡型号和配套固件。'+diagnostic,'ec-target-unavailable'],
    ['无法核实板载 NOR 或分区布局，未开始刷写。请核对板卡和固件。只更新系统时，可选「仅刷系统盘」重新预览。 '+generic+diagnostic,'无法核实板载 NOR 或分区布局，未开始刷写。请核对板卡和固件。只更新系统时，可选「仅刷系统盘」重新预览。'+diagnostic,'nor-storage-unavailable'],
    [hint+' '+generic+': storage unavailable',hint+' '+generic+': storage unavailable']
  ]) {
    const h = harness();
    h.api.open(board);
    h.take('/api/flash-capabilities').resolve(capabilities);
    await drain();
    h.take('/api/tasks').resolve({tasks:[{id:'server-preview',kind:'flash-preview',state:'running',
      flash:{preview_intent:{artifact_id:artifact.id,mode:'full'},preview_source:artifact}}]});
    await drain();
    const task = {id:'server-preview',kind:'flash-preview',state:'failed',error,flash:{error_code:code}};
    h.take('/api/task?id=server-preview').resolve({task});
    await drain();
    assert.equal(task.error,error);
    for (const id of ['fl-status','fl-task-status']) assert.equal(h.get(id).textContent,expected);
    assert.equal(h.get('fl-task-status').hidden,true,'only one copy of the same error should be shown');
    assert.equal(h.get('fl-start').disabled,true);
    assert.equal(h.requests.some(r => r.url==='/api/flash-plan' || r.url==='/api/task-start'),false);
  }
});

test('server task history restores an active preview when browser storage is unavailable', async () => {
  const h=harness();h.api.open(board);h.take('/api/flash-capabilities').resolve(capabilities);await drain();
  h.take('/api/tasks').resolve({tasks:[{id:'server-preview',kind:'flash-preview',state:'running',
    progress:{phase:'checking-layout'},flash:{preview_intent:{artifact_id:artifact.id,mode:'full'},preview_source:artifact}}]});await drain();
  assert.match(h.get('fl-task-id').textContent,/server-preview/);
  assert.equal(h.get('fl-cancel').textContent,'取消预览');
  h.take('/api/task?id=server-preview').resolve({task:{id:'server-preview',state:'failed',error:'layout changed'}});await drain();
  assert.match(h.get('fl-status').textContent,/layout changed/);assert.equal(h.get('fl-start').disabled,true);
});

test('ordinary open ignores a legacy completed receipt and restores the current running flash', async () => {
  const storage = new Map([['decklab-flash-task:' + board.serial, 'old-receipt']]), h = harness(storage);
  h.api.open(board); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  const old = {id:'old', kind:'flash', state:'completed', request_id:'old-receipt',
    progress:{phase:'verifying-system', done:12884901888, total:12884901888}};
  h.take('/api/task?request_id=old-receipt').resolve({task:old}); await drain();
  h.take('/api/tasks').resolve({tasks:[old, {id:'current', kind:'flash', state:'running',
    progress:{phase:'writing', done:10, total:100}}]}); await drain();
  assert.match(h.get('fl-task-id').textContent, /current/);
  assert.doesNotMatch(h.get('fl-progress-text').textContent, /12884901888/);
});

test('a cancelled flash ends the progress display and keeps unconfirmed write results distinct from a skip', async () => {
  for (const [phase, error, status] of [
    ['verifying-system', 'task cancelled', /已取消.*回读校验.*核对.*写入/],
    ['verifying-nor', 'task cancelled', /已取消.*回读校验.*核对.*写入/],
    ['verifying', 'task cancelled', /已取消.*回读校验.*核对.*写入/],
    ['writing', 'task cancelled', /^任务已取消$/],
    ['verifying-system', 'cleanup unconfirmed', /cleanup unconfirmed/],
  ]) {
    const h = harness();
    const task = {id:'cancelled-flash', kind:'flash', state:'cancelled', error, progress:{phase, done:0, total:1024},
      flash:{write_result:'unknown-or-partial', verify_result:'not-completed', cleanup_confirmed:true}};
    h.api.open(board, task); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
    assert.equal(h.get('fl-progress').hidden,true);
    assert.doesNotMatch(h.get('fl-progress-text').textContent,/0%|正在/);
    assert.match(h.get('fl-task-status').textContent,status);
    assert.match(h.get('fl-results').textContent,/写入结果未知或可能部分完成/);
    assert.doesNotMatch(h.get('fl-results').textContent,/用户跳过|已完成校验/);
    assert.ok(!h.requests.some(r=>r.url==='/api/task-start' || r.url==='/api/task-cancel'));
  }
});

test('a finished reset step reports the actual write receipt without implying another write is necessary', async () => {
  const error = 'flashing executor reported failure（诊断 3317962e9872）';
  const task = {id:'reset', kind:'flash', state:'failed', progress:{phase:'resetting', done:0, total:0}, error,
    flash:{cleanup_confirmed:true, write_result:'completed', boot_result:'unknown'},
    result:{written_bytes:1392764, write_result:'completed', boot_result:{status:'unknown'}}};
  for (const [change, confirmed] of [
    [{},true], [{result:undefined},true],
    [{flash:{...task.flash, recovery_required:true}},false],
    [{flash:{...task.flash, cleanup_confirmed:false}},false],
    [{flash:{...task.flash, write_result:'unknown'}},false],
    [{result:{...task.result, write_result:'partial'}},false],
    [{result:{...task.result, boot_result:'reset-command-acknowledged'}},false],
    [{state:'interrupted'},false], [{state:'cancelled'},false],
  ]) {
    const h = harness();
    h.api.open(board, {...task,...change}); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
    assert.doesNotMatch(h.get('fl-progress-text').textContent,/正在复位/);
    const message = h.get('fl-task-status').textContent;
    assert.ok(message.includes('3317962e9872'));
    if (confirmed) assert.match(message,/写入已完成.*未确认复位.*启动状态.*避免重复刷写/);
    else assert.doesNotMatch(message,/写入已完成/);
    assert.ok(!h.requests.some(r => r.url === '/api/task-start'));
  }
});

test('an unseen write receipt opens once; reopening after completion starts in setup', async () => {
  const key = 'decklab-flash-task:' + board.serial;
  const storage = new Map([[key,'write/latest']]), h = harness(storage);
  const latest = {id:'latest', request_id:'latest', kind:'flash', state:'completed',
    progress:{phase:'resetting', done:0, total:0},
    flash:{written_bytes:1883586158, write_result:'completed', verify_result:'not-requested'}};
  h.api.open(board); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/task?request_id=latest').resolve({task:latest}); await drain();
  assert.match(h.get('fl-progress-text').textContent, /本次写入.*1883586158 B/);
  assert.match(h.get('fl-results').textContent, /校验结果未执行/);
  assert.equal(h.get('fl-progress').hidden,true);
  assert.equal(storage.has(key),false);
  h.get('fl-close').click(); h.api.open({...board});
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks:[latest]}); await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'setup');
  assert.equal(h.get('fl-task-id').textContent,'');
  const old = {...latest, id:'older', progress:{phase:'verifying-system',done:12884901888,total:12884901888},
    flash:{written_bytes:13157531648, verify_result:'verified'}};
  h.api.open(board, old); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  assert.match(h.get('fl-task-id').textContent,/older/);
  assert.match(h.get('fl-progress-text').textContent,/本次写入.*13157531648 B/);
  assert.doesNotMatch(h.get('fl-progress-text').textContent,/12884901888/);
  assert.ok(!h.requests.some(r => r.url === '/api/task-start'));
});

test('USB-only refresh shows the unseen write once after a lost response, without writing again', async () => {
  const storage = new Map(), target = {...scopedUSB, supported:true}, key = 'decklab-flash-task:' + target.target_id;
  async function reopen() {
    const h = harness(storage);
    h.api.open(null, null, 'usb', 'normal');
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    return h;
  }
  const h = await reopen(), caps = {...capabilities, ...target, board_serial:target.serial};
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-capabilities').resolve(caps); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'prepared',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}});
  await drain();
  h.get('fl-start').click(); h.get('fl-start').click();
  const sent = h.take('/api/task-start'), request = sent.payload.request_id;
  sent.reject(new Error('lost response')); await drain();
  assert.equal(h.paths.filter(path => path === '/api/task-start').length,1);
  assert.equal(storage.get(key),'write/' + request);
  const task = {id:'usb-write',kind:'flash',state:'completed',request_id:request,
    flash_targets:[{target_id:target.target_id,generation:target.target_generation}],board_targets:[target.serial],
    flash:{native_execute:'native-ready-flash-v1',plan_id:'prepared',request_id:request,request_serial:target.serial,
      target_id:target.target_id,target_generation:target.target_generation,
      written_bytes:32,write_result:'completed',verify_result:'not-requested'}};
  const refreshed = await reopen();
  refreshed.take('/api/task?request_id=' + request).resolve({task}); await drain();
  assert.match(refreshed.get('fl-task-id').textContent,/usb-write/);
  assert.match(refreshed.get('fl-progress-text').textContent,/本次写入.*32 B/);
  assert.equal(storage.has(key),false);
  const next = await reopen();
  next.take('/api/tasks').resolve({tasks:[task]}); await drain();
  next.take('/api/flash-capabilities').resolve(caps); await drain();
  assert.equal(next.get('flash-dialog').dataset.stage,'setup');
  assert.equal(next.get('fl-task-id').textContent,'');
  assert.ok(![...refreshed.paths,...next.paths].some(path => ['/api/task-start','/api/flash-plan','/api/flash-target'].includes(path)));
});

test('a lost RAM boot reply restores the original result once on the same device or its recorded loader', async () => {
  const original = '1'.repeat(24), loader = '2'.repeat(24);
  for (const [chip, generation, state] of [['k1',loader,'failed'], ['k3',loader,'completed'], ['k3',original,'completed']]) {
    const target = {...scopedUSB, chip, mode:'loader', supported:true, target_generation:generation};
    const request = 'lost-ram', key = 'decklab-flash-task:' + target.target_id;
    const storage = new Map([[key, 'write/' + request]]), h = harness(storage);
    h.api.open(null, null, 'usb', 'ram');
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    const task = {id:'ram-original', kind:'ram-boot', state, request_id:request,
      flash_targets:[{target_id:target.target_id,generation:original}], board_targets:[target.serial],
      error:state === 'failed' ? '内存启动交接未确认' : '',
      flash:{operation:'ram-boot', request_serial:target.serial, request_id:request, target_id:target.target_id,
        target_generation:original, write_result:'not-started', cleanup_confirmed:true,
        ...(generation === loader && {bootrom_ram_boot:true, ram_loader_issued:true,
          prepared_loader_observed:true, prepared_target_generation:loader})},
      result:{write_result:'not-started', ...(state === 'completed' && {handoff:'acknowledged'})}};
    h.take('/api/task?request_id=' + request).resolve({task}); await drain();
    assert.match(h.get('fl-task-id').textContent,/ram-original/);
    if (state === 'completed') {
      assert.match(h.get('fl-results').textContent,/启动命令.*串口/);
      assert.doesNotMatch(h.get('fl-task-status').textContent,/新刷写/);
    } else assert.match(h.get('fl-task-status').textContent,/交接未确认/);
    assert.equal(storage.has(key),false);
    assert.ok(!h.paths.some(path => ['/api/task-start','/api/flash-plan','/api/flash-target'].includes(path)));
  }
});

test('a RAM receipt from another attachment or an unobserved loader is not adopted on USB rediscovery', async () => {
  const original = '1'.repeat(24), loader = '2'.repeat(24);
  const target = {...scopedUSB, chip:'k3', mode:'loader', supported:true, target_generation:loader};
  for (const change of [{request_id:'other'}, {request_serial:'OTHER'}, {target_id:'other'}, {operation:'stream'},
      {prepared_loader_observed:false}, {ram_loader_issued:false}, {bootrom_ram_boot:false},
      {prepared_target_generation:'3'.repeat(24)}, {target_generation:undefined}]) {
    const h = harness(new Map([['decklab-flash-task:' + target.target_id, 'write/ram-lost']]));
    h.api.open(null, null, 'usb', 'ram');
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    const task = {id:'ram-previous', kind:'ram-boot', state:'completed', request_id:'ram-lost',
      flash:{operation:'ram-boot', request_serial:target.serial, request_id:'ram-lost',
        target_id:target.target_id, target_generation:original, prepared_target_generation:loader,
        bootrom_ram_boot:true, ram_loader_issued:true, prepared_loader_observed:true, ...change},
      result:{write_result:'not-started',handoff:'acknowledged'}};
    h.take('/api/task?request_id=ram-lost').resolve({task}); await drain();
    h.take('/api/tasks').resolve({tasks:[task]}); await drain();
    assert.equal(h.get('fl-task-id').textContent,'');
    assert.equal(h.get('fl-results').textContent,'');
    assert.ok(!h.paths.includes('/api/task-start'));
  }
});

test('USB-only recovery of a failed stream requires the original request, board and USB generation', async () => {
  const target = {...scopedUSB, supported:true};
  for (const change of [null, {request_id:'other'}, {request_serial:'OTHER'}, {target_id:'other'},
      {target_generation:'previous'}, {target_generation:undefined}, {operation:'storage-inventory'},
      {operation:'nor-workspace',native_execute:'native-ready-flash-v1',plan_id:''}]) {
    const h = harness(new Map([['decklab-flash-task:' + target.target_id,'write/lost']]));
    h.api.open(null, null, 'usb', 'normal');
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    const task = {id:'stream-attempt',kind:'flash',state:'failed',request_id:'lost',
      flash:{operation:'stream',request_id:'lost',request_serial:target.serial,target_id:target.target_id,
        target_generation:target.target_generation,write_result:'partial-or-unknown',...change}};
    h.take('/api/task?request_id=lost').resolve({task}); await drain();
    if (change) {
      h.take('/api/tasks').resolve({tasks:[task]}); await drain();
      assert.equal(h.get('fl-task-id').textContent,'');
    } else assert.match(h.get('fl-task-id').textContent,/stream-attempt/);
    assert.ok(!h.paths.includes('/api/flash-stream') && !h.paths.includes('/api/task-start'));
  }
});

test('refresh finds an original flash request even when it is no longer on the first history page', async () => {
  const storage=new Map(),h=harness(storage);await open(h);h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'fixed-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}});await drain();
  h.get('fl-start').click();const sent=h.take('/api/task-start');sent.reject(new Error('receipt lost'));await drain();
  const fresh=harness(storage);fresh.api.open(board);fresh.take('/api/flash-capabilities').resolve(capabilities);await drain();
  const lookup=fresh.take('/api/task?request_id=');assert.ok(lookup.url.includes(sent.payload.request_id));
  lookup.resolve({task:{id:'original-write',kind:'flash',state:'running',request_id:sent.payload.request_id,
    progress:{phase:'writing',done:16,total:32},flash:{request_id:sent.payload.request_id}}});await drain();
  assert.match(fresh.get('fl-task-id').textContent,/original-write/);
  assert.equal(fresh.requests.some(r=>r.url==='/api/task-start'||r.url.startsWith('/api/tasks')),false);
});

test('lost preview response recovers its original request without submitting a new preview', async () => {
  const h=harness();await open(h);h.get('fl-plan').click();const lost=h.take('/api/flash-plan');
  lost.reject(new Error('network response lost'));await drain();assert.equal(h.get('fl-recover').hidden,false);
  h.get('fl-recover').click();const recovered=h.take('/api/task?request_id=');
  assert.ok(recovered.url.includes(lost.payload.request_id));
  recovered.resolve({task:{id:'original-preview',state:'completed',result:{plan:{id:'original-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}}});await drain();
  assert.equal(h.get('fl-start').disabled,false);assert.equal(h.get('fl-recover').hidden,true);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('an uncertain loader preview admission can only look up its original request', async () => {
  const h = harness(), target = {target_id:'preview-loader', target_generation:'loader-generation', mode:'loader'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities}); await drain();
  h.get('fl-cache').click(); h.chooseImage(artifact);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan'), requestId = preview.payload.request_id;
  preview.resolve({ok:false, error:'registry outcome unknown', request_id:requestId, task_id:'loader-preview'}, 503);
  await drain();
  assert.equal(h.get('fl-recover').hidden, false);
  assert.equal(h.get('fl-plan').disabled, true);
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-recover').click();
  const lookup = h.take('/api/task?request_id=');
  const query = new URL(lookup.url,'http://test').searchParams;
  assert.equal(query.get('request_id'),requestId);
  assert.equal(query.get('target_generation'),target.target_generation);
  lookup.resolve({task:{id:'loader-preview', kind:'flash-preview', request_id:requestId, state:'completed',
    result:{plan:{id:'loader-plan', target_id:target.target_id, target_generation:target.target_generation,
      writes:[{storage:'disk-a', partition:'rootfs', size:32}]}}}}); await drain();
  assert.equal(h.get('fl-start').disabled, false);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('a loader preview with a retained recovery receipt keeps its original attempt visible', async () => {
  const h = harness(), target = {target_id:'retained-loader', target_generation:'retained-generation', mode:'loader'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities}); await drain();
  h.get('fl-cache').click(); h.chooseImage(artifact);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  preview.resolve({task:{id:'retained-loader-preview', kind:'flash-preview', request_id:preview.payload.request_id,
    state:'interrupted', error:'loader stopped status unknown', flash:{attempt_id:'original-preview-attempt',
      recovery_required:true, write_result:'not-started'}}},202); await drain();
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.get('fl-recovery-field').hidden, false);
  assert.match(h.get('fl-task-id').textContent,/retained-loader-preview/);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('preview recovery permits one lookup and rejects a different request receipt', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').reject(new Error('network response lost')); await drain();
  h.get('fl-recover').click(); const lookup = h.take('/api/task?request_id=');
  h.get('fl-recover').click();
  assert.equal(h.requests.some(r => r.url.startsWith('/api/task?request_id=')),false);
  lookup.resolve({task:{id:'other-preview', kind:'flash-preview', request_id:'different-request', state:'completed',
    result:{plan:{id:'other-plan', writes:[{storage:'disk-a', partition:'rootfs', size:32}]}}}}); await drain();
  assert.match(h.get('fl-status').textContent,/预览回执与原请求不匹配/);
  assert.equal(h.get('fl-start').disabled,true);
  assert.equal(h.get('fl-recover').hidden,false);
  h.get('fl-start').click();
  assert.equal(h.requests.some(r => r.url === '/api/task-start' || r.url === '/api/flash-plan'),false);
});

test('recovering a completed preview without write scope leaves Confirm disabled', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  const lost = h.take('/api/flash-plan');
  lost.reject(new Error('network response lost')); await drain();
  h.get('fl-recover').click();
  const recovered = h.take('/api/task?request_id=');
  assert.ok(recovered.url.includes(lost.payload.request_id));
  recovered.resolve({task:{id:'incomplete-preview', state:'completed', result:{plan:{id:'missing-writes'}}}}); await drain();
  assert.match(h.get('fl-status').textContent, /缺少写入范围/);
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-start').click();
  assert.equal(h.requests.some(request => ['/api/flash-plan', '/api/task-start'].includes(request.url)), false);
});

test('recovering an original preview with no plan explains why confirmation is unavailable', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  const lost = h.take('/api/flash-plan');
  lost.reject(new Error('network response lost')); await drain();
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task:{id:'incomplete-preview', kind:'flash-preview',
    request_id:lost.payload.request_id, state:'completed', result:{inspection:{storages:[]}}}});
  await drain();
  assert.match(h.get('fl-status').textContent, /缺少写入范围/);
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.some(request => ['/api/flash-plan', '/api/task-start'].includes(request.url)), false);
});

test('a recovered plan marked not ready must explicitly describe a supported preparation step', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  const lost = h.take('/api/flash-plan');
  lost.reject(new Error('network response lost')); await drain();
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task:{id:'not-ready-preview', kind:'flash-preview',
    request_id:lost.payload.request_id, state:'completed', result:{plan:{id:'incomplete-plan', mode:'full', ready:false, writes:[]}}}});
  await drain();
  assert.match(h.get('fl-status').textContent, /缺少写入范围/);
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-start').click();
  assert.equal(h.requests.some(request => ['/api/flash-plan', '/api/task-start'].includes(request.url)), false);
});

test('original loader preview recovery restores a held device without another preview', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  const lost = h.take('/api/flash-plan');
  lost.reject(new Error('network response lost')); await drain();
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task:{id:'loader-preview-hold', kind:'flash-preview',
    request_id:lost.payload.request_id, state:'interrupted', error:'loader cleanup unconfirmed',
    flash:{attempt_id:'loader-preview-attempt', recovery_required:true}}});
  await drain();
  assert.match(h.get('fl-task-id').textContent,/loader-preview-hold/);
  assert.equal(h.get('fl-recovery-field').hidden, false);
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.some(request => ['/api/flash-plan', '/api/task-start'].includes(request.url)), false);
});

test('loader previews for a different USB attachment cannot enable confirmation', async () => {
  const target = {target_id:'direct-target', target_generation:'confirmed-loader'};
  for (const recover of [false, true]) {
    const h = harness();
    h.api.open(target);
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target, capabilities}); await drain();
    h.get('fl-cache').click(); h.chooseImage(artifact);
    h.get('fl-plan').click(); const request = h.take('/api/flash-plan');
    assert.equal(request.payload.target_generation, target.target_generation);
    const result = {plan:{id:'other-loader-plan', target_id:target.target_id, target_generation:'previous-loader',
      writes:[{storage:'disk-a', partition:'rootfs', size:32}]}};
    if (recover) {
      request.reject(new Error('lost preview acknowledgment')); await drain();
      h.get('fl-recover').click();
      h.take('/api/task?request_id=').resolve({task:{id:'original-preview', state:'completed', result}});
    } else request.resolve(result);
    await drain();
    assert.match(h.get('fl-status').textContent, /USB 刷机连接已变化/);
    assert.equal(h.get('fl-start').disabled,true);
    h.get('fl-start').click();
    assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
  }
});

test('selection timeout has a persistent recovery entry which only detects devices', async () => {
  const h=harness(),expired={...norReady,state:'failed',error:'flash partition selection timed out; storage was not written'};
  h.api.open(norTarget,expired);await drain();
  assert.equal(h.get('fl-new').hidden,false);assert.equal(h.get('fl-new').disabled,false);
  assert.equal(h.get('fl-new').textContent,'重新检测设备');
  assert.equal(h.get('flash-dialog').dataset.stage,'run');
  assert.match(h.get('fl-task-status').textContent,/确认已超时.*未开始写入.*重新检测/);
  h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-new').hidden,false);assert.match(h.get('fl-task-status').textContent,/确认已超时/);
  h.get('fl-new').click();const detect=h.take('/api/flash-discover');
  assert.equal(detect.payload,undefined);assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  detect.resolve({targets:[]});await drain();
  h.api.open(norTarget,{...expired,flash:{...expired.flash,recovery_required:true}});await drain();
  assert.equal(h.get('fl-new').hidden,true);
  assert.match(h.get('fl-task-status').textContent,/恢复占用/);
});

test('selection confirmation shows remaining time before expiry', async () => {
  const h=harness();h.api.open(norTarget,{...norReady,flash:{...norReady.flash,selection_deadline:Date.now()/1000+90}});await drain();
  assert.match(h.get('fl-task-status').textContent,/确认剩余.*1:[23][09]/);
  assert.equal(h.get('fl-new').hidden,true);
});

test('new previews use the current defaults, editing drops the plan and execution resumes in its own stage', async () => {
  const storage = new Map([['decklab-flash-image', JSON.stringify({id:artifact.id, mode:'full', verify:'if-supported', reset_after:false})]]);
  const h = harness(storage);
  h.api.open(board); h.take('/api/flash-capabilities').resolve({...capabilities,reset_after_supported:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const stage = () => h.get('flash-dialog').dataset.stage;
  assert.equal(stage(),'setup');
  assert.equal(h.get('fl-reset-after').checked,true);
  // Uncommitted element changes cannot alter the preview's write options.
  h.get('fl-verify').value='if-supported';
  h.get('fl-reset-after').checked=false;
  h.get('fl-plan').click(); const first = h.take('/api/flash-plan');
  assert.equal(first.payload.verify,'none'); assert.equal(first.payload.reset_after,true);
  assert.equal(h.get('fl-verify').value,'none'); assert.equal(h.get('fl-reset-after').checked,true);
  assert.equal(stage(),'setup'); assert.equal(h.get('fl-preview-overall').hidden,false);
  first.resolve({plan:{id:'first',writes:[{storage:'disk-a',size:32}]}}); await drain();
  assert.equal(h.get('fl-review').hidden,false); h.get('fl-edit').click();
  assert.equal(stage(),'setup'); assert.equal(h.get('fl-start').disabled,true);
  h.get('fl-verify').value='required'; h.get('fl-verify').emit('change');
  h.get('fl-reset-after').checked=false; h.get('fl-reset-after').emit('change');
  h.get('fl-plan').click(); const next = h.take('/api/flash-plan');
  assert.equal(next.payload.verify,'required'); assert.equal(next.payload.reset_after,false);
  next.resolve({plan:{id:'edited',writes:[{storage:'disk-a',size:32}]}}); await drain();
  h.get('fl-start').click(); const start = h.take('/api/task-start'); assert.equal(start.payload.plan_id,'edited');
  start.resolve({task:{id:'running',kind:'flash',state:'running',progress:{phase:'writing'}}}); await drain();
  h.get('fl-close').click(); h.api.open(board);
  assert.equal(stage(),'run'); assert.equal(h.get('fl-setup').hidden,true); assert.equal(h.get('fl-review').hidden,true);
  assert.equal(h.get('fl-new').hidden,true); assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('optional readback and explicit reset are sealed by a fresh preview', async () => {
  const h=harness();h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,reset_after_supported:true});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');
  h.get('fl-verify').value='none';h.get('fl-verify').emit('change');
  h.get('fl-reset-after').checked=true;h.get('fl-reset-after').emit('change');
  h.get('fl-plan').click();const plan=h.take('/api/flash-plan');
  assert.equal(plan.payload.verify,'none');assert.equal(plan.payload.reset_after,true);
  plan.resolve({plan:{id:'reset-plan',binding_revision:7,verify:'none',reset_after:true,writes:[{storage:'disk-a',partition:'rootfs-a',size:32}]}});await drain();
  assert.equal(h.get('fl-confirm-options').hidden,false);
  assert.equal(h.get('fl-verify').value,'none');
  assert.equal(h.get('fl-reset-after').checked,true);
  h.get('fl-reset-after').checked=false;h.get('fl-reset-after').emit('change');
  assert.equal(h.get('fl-start').disabled,true);
  h.api.open({...board,key:'other',serial:'SN-OTHER'});
  assert.equal(h.get('fl-reset-after').checked,false);
});

test('footer settings persist without an image and a reviewed change only submits a new preview', async () => {
  const storage=new Map(),first=harness(storage);
  first.api.open(null);first.get('fl-verify').value='required';first.get('fl-verify').emit('change');
  first.get('fl-reset-after').checked=false;first.get('fl-reset-after').emit('change');
  assert.equal(storage.has('decklab-flash-image'),false);
  const h=harness(storage);h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,reset_after_supported:true});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  assert.equal(h.get('fl-verify').value,'required');assert.equal(h.get('fl-reset-after').checked,false);
  h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'original',verify:'required',writes:[{size:32}]}});await drain();
  h.get('fl-reset-after').checked=true;h.get('fl-reset-after').emit('change');
  const preview=h.take('/api/flash-plan');assert.equal(preview.payload.reset_after,true);
  assert.equal(h.get('fl-start').disabled,true);
  preview.resolve({plan:{id:'changed',verify:'required',reset_after:true,writes:[{size:32}]}});await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-start').click();assert.equal(h.take('/api/task-start').payload.plan_id,'changed');
});

test('write defaults still read the old image draft when newer settings are unreadable', async () => {
  const storage = new Map([
    ['decklab-flash-image', JSON.stringify({id:artifact.id, mode:'full', write_options:{verify:'if-supported', reset_after:false}})],
    ['decklab.flash-options.v1', '{invalid-json'],
  ]);
  const h = harness(storage);
  h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities, reset_after_supported:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-verify').value, 'if-supported');
  assert.equal(h.get('fl-reset-after').checked, false);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.verify, 'if-supported');
  assert.equal(preview.payload.reset_after, false);
});

test('image store selection only prepares current board and stale choices cannot cross devices', async () => {
  const h=harness();await open(h);h.get('fl-store').click();
  h.chooseImage({id:'global-image',name:'opensbi.itb',size:32,sha256:'b'.repeat(64)});
  assert.equal(h.get('fl-artifact').value,'global-image');assert.equal(h.get('fl-mode').value,'partitions');
  assert.equal(h.get('fl-start').disabled,true);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.api.open({...board,key:'board-2',serial:'SN-2'});
  assert.throws(()=>h.chooseImage(artifact),/当前设备或任务状态已变化/);
});

test('cached image selection explains the required NOR read instead of promising a disabled preview', async () => {
  const h=harness();h.api.open(norTarget);h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:{...capabilities,
    nor_workspace_supported:true,preparable:true,modes:['partitions'],storages:[]}});await drain();
  h.get('fl-cache').click();h.chooseImage({id:'os-package',name:'os.tar.gz',size:1024});
  assert.equal(h.get('fl-plan').disabled,true);
  assert.match(h.get('fl-status').textContent,/先读取设备存储/);
  assert.equal(h.get('fl-read-nor').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('OS package in a read workspace previews GPT and all package payloads without selecting partitions', async () => {
  const h=harness(), state=JSON.parse(JSON.stringify(norReady));
  state.flash.nor_before.partitions.push({name:'rootfs',content:{version:'NOR-only fixture'}});
  h.api.open(norTarget,state);await drain();
  h.get('fl-cache').click();h.chooseImage({id:'os-package',name:'os.tar.gz',size:1024});
  const inspect=h.take('/api/flash-selection');assert.equal(inspect.payload.mode,'full');
  assert.match(h.get('fl-progress-text').textContent, /解析镜像包/);
  assert.equal(inspect.payload.artifact_id,'os-package');assert.deepEqual(inspect.payload.selections,[]);
  const os={layout_digest:'os-gpt',storages:[{id:'active',physical_device:'scsi:0',label:'System disk scsi:0',partitions:[
    {name:'ESP',offset:1048576,size:272629760},{name:'rootfs',offset:273678336,size:12884901888}]}]};
  const candidates=['ESP','rootfs'].map(partition=>({artifact_id:'os-package',storage:'active',partition}));
  inspect.resolve({plan:{id:'catalogue-os',verify:'if-supported',ready:false,writes:[],catalogue:[
    {name:'partition_universal.json',selected:true,referenced:true,partitions:[{name:'ESP',payload:'esp.vfat'},{name:'rootfs',payload:'rootfs.ext4'}]},
    {name:'partition_nor.json',selected:false,referenced:false,partitions:[{name:'uboot',payload:'edk2.itb'}]}]},inspection:os,payload_candidates:candidates});await drain();
  assert.equal(h.get('fl-mode').disabled,false);assert.equal(h.get('fl-mode').value,'full');
  assert.equal(h.get('fl-target-storage').disabled,false);assert.equal(h.get('fl-verify').disabled,false);
  assert.equal(partitionRows(h).length,2);assert.equal(h.get('fl-partitions-field').hidden,false);
  assert.match(h.get('fl-package-contents').textContent,/不在本次刷机配置/);
  assert.match(h.get('fl-current-layout').textContent,/整包拟写入布局/);
  const rootfs=partitionRows(h).find(row=>row.partitionId==='rootfs');
  assert.match(rootfs.current.textContent,/尚未读取/);
  assert.doesNotMatch(rootfs.current.textContent,/NOR-only fixture/);
  assert.equal(rootfs.sourceName.textContent,'rootfs.ext4');
  assert.match(h.get('fl-nor-current').textContent,/NOR 分区与版本/);
  assert.match(h.get('fl-nor-current').textContent,/opensbi/);
  assert.equal(partitionRows(h).some(row=>row.checkbox.checked),false);
  const poll=[...h.timers.values()][0];poll();h.take('/api/task?id=').resolve({task:JSON.parse(JSON.stringify(norReady))});await drain();
  assert.equal(h.get('fl-mode').value,'full');assert.equal(partitionRows(h)[0].partitionId,'ESP');
  h.get('fl-select').click();const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.target_storage, undefined, 'keep the initial automatically resolved disk intent');
  assert.equal(preview.payload.plan_id,'catalogue-os');assert.equal(preview.payload.layout_digest,'nor-live');
  assert.equal(preview.payload.mode,'full');assert.deepEqual(preview.payload.selections,[]);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  preview.resolve({plan:{id:'write-os',write_layout:true,confirm_after_prepare:true,writes:[
    {storage:'active',partition:'layout',kind:'layout',target:'gpt',size:1},
    {storage:'active',partition:'ESP',size:2},{storage:'active',partition:'rootfs',size:3}]}});await drain();
  assert.match(h.get('fl-preview').textContent,/覆盖系统盘 GPT/);
  assert.match(h.get('fl-select').textContent,/确认包内全部/);
  h.get('fl-select').click();const commit=h.take('/api/flash-selection');assert.equal(commit.payload.plan_id,'write-os');
  assert.equal(commit.payload.preview,undefined);assert.equal(commit.payload.artifact_id,undefined);
});

test('NOR Firmware verification changes never inherit the default UFS system disk', async () => {
  const h=harness(),pkg={id:'firmware',name:'Debian-13-Firmware-K3-202611161333.tar.gz',size:3153902};
  const ready={...norReady,flash:{...norReady.flash,storage_inventory:{default_storage:'scsi:0',
    priority_source:'eeprom:UFS',storages:[{id:'scsi:0',size:128*1024**3,partitions:[]}]}}};
  const result={plan:{id:'nor-catalogue',verify:'if-supported',writes:[],catalogue:[{format:'mtd',selected:true,partitions:[]}]},
    inspection:norReady.flash.inspection,payload_candidates:['opensbi','env'].map(partition=>({storage:'active',partition,artifact_id:pkg.id}))};
  h.api.open(norTarget,ready);await drain();h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve(result);await drain();
  assert.equal(h.get('fl-target-storage-field').hidden,true);assert.equal(h.get('fl-target-storage').value,'');
  h.get('fl-verify').value='none';h.get('fl-verify').emit('change');
  const inspect=h.take('/api/flash-selection');assert.equal(inspect.payload.verify,'none');
  assert.equal('target_storage' in inspect.payload,false);assert.equal(h.get('fl-target-storage-field').hidden,true);
  inspect.resolve({...result,plan:{...result.plan,id:'nor-no-readback',verify:'none'}});await drain();
  assert.equal(h.get('fl-select').disabled,false);assert.equal(h.get('fl-verify').value,'none');
  h.get('fl-select').click();const preview=h.take('/api/flash-selection');
  assert.equal('target_storage' in preview.payload,false);assert.equal(preview.payload.verify,'none');
  assert.equal(preview.payload.mode,'full');assert.deepEqual(preview.payload.selections,[]);
});

test('cancelled storage read unlocks the image picker and ignores late updates from the old task', async () => {
  const h = harness();
  h.api.open(norTarget, norReady);
  await drain();
  const oldPoll = [...h.timers.values()][0];
  oldPoll();
  const late = h.take('/api/task?id=');
  h.get('fl-cancel').click();
  h.take('/api/task-cancel').resolve({task:{...norReady, state:'cancelled', error:'task cancelled',
    flash:{...norReady.flash, write_result:'not-started', recovery_required:false}}});
  await drain();
  h.take('/api/flash-discover').resolve({targets:[]}); await drain();
  assert.equal(h.get('flash-dialog').dataset.stage, 'setup');
  for (const key of ['fl-local','fl-cache','fl-store']) assert.equal(h.get(key).disabled, false);
  h.get('fl-cache').click();
  h.chooseImage({id:'replacement', name:'next.tar.gz', size:1024});
  late.resolve({task:norReady});
  await drain();
  assert.equal(h.get('fl-artifact').value, 'replacement');
  assert.equal(h.get('fl-cache').disabled, false);
  assert.equal(h.requests.some(r => r.url === '/api/task-start' || r.url === '/api/flash-selection'), false);
});

test('two-disk workspace keeps the explicit disk and companion throughout package review', async () => {
  const h = harness();
  const storages = ['scsi:0','nvme:0'].map(id => ({id, size:64*1024**3}));
  const state = {...norReady, flash:{...norReady.flash, storage_inventory:{default_storage:'scsi:0', storages}}};
  h.api.open(norTarget, state);
  await drain();
  const disk = h.get('fl-target-storage');
  assert.equal(h.get('fl-target-storage-field').hidden, false);
  assert.equal(disk.value, '');
  assert.equal(disk.disabled, false);
  disk.value = 'nvme:0';
  disk.emit('change');
  h.get('fl-cache').click();
  h.chooseImage({id:'os', name:'os.tar.gz', size:2000, firmware:{id:'fw', name:'Firmware.tar.gz', size:1024}});
  const first = h.take('/api/flash-selection');
  assert.equal(first.payload.target_storage, 'nvme:0');
  assert.equal(first.payload.firmware_artifact_id, 'fw');
  first.resolve({plan:{id:'both', firmware_artifact_id:'fw', writes:[]}, inspection:{layout_digest:'table',
    storages:[{id:'active', physical_device:'nvme:0', partitions:[{name:'rootfs', size:1000}]}]}});
  await drain();
  assert.equal(disk.value, 'nvme:0');
  h.get('fl-select').click();
  const next = h.take('/api/flash-selection');
  assert.equal(next.payload.plan_id, 'both');
  assert.equal(next.payload.target_storage, 'nvme:0');
  assert.equal(next.payload.firmware_artifact_id, 'fw');
  assert.equal(next.payload.preview, true);
});

test('a USB workspace task reached from its serial board keeps the task USB scope', async () => {
  const h=harness(),pkg={id:'firmware-usb',name:'Firmware.tar.gz',size:1024};
  const ready={...norReady,board_targets:['SN-1'],flash:{...norReady.flash,request_serial:''}};
  h.api.open(board);h.take('/api/flash-capabilities?key=').resolve({supported:false,
    reason:'flashing is not configured for this board',board_serial:'SN-1'});await drain();
  h.take('/api/tasks').resolve({tasks:[ready]});await drain();
  const restored=h.take('/api/flash-capabilities');assert.match(restored.url,/target_id=nor-fixture/);
  restored.resolve({...capabilities,reset_after_supported:true});await drain();
  h.get('fl-cache').click();h.chooseImage(pkg);
  const inspect=h.take('/api/flash-selection');
  assert.equal(inspect.payload.target_id,'nor-fixture');assert.equal(inspect.payload.target_generation,'brom-original');
  assert.equal('key' in inspect.payload,false);
});

test('a failed automatic package inspection is not retried on every task poll', async () => {
  const h=harness(),pkg={id:'firmware-fail',name:'Firmware.tar.gz',size:1024};
  const ready={...norReady,flash:{...norReady.flash,storage_inventory:{default_storage:'scsi:0',
    priority_source:'eeprom:UFS',storages:[{id:'scsi:0',size:128*1024**3,partitions:[]}]}}};
  h.api.open(norTarget,ready);await drain();
  h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({error:'flashing is not configured for this board'},404);await drain();
  for (let round=0;round<3;round++) {
    for (const [id,fn] of [...h.timers]) { h.timers.delete(id); fn(); }
    await drain();
    while (h.requests.some(r=>r.url.startsWith('/api/task?id='))) h.take('/api/task?id=').resolve({task:ready});
    await drain();
  }
  assert.equal(h.requests.some(r=>r.url==='/api/flash-selection'),false);
  assert.match(h.get('fl-status').textContent,/not configured/);
});

test('a newer layout read discards an in-flight catalogue and allows a fresh inspection', async () => {
  const h=harness(), pkg={id:'layout-package',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();
  h.get('fl-cache').click();h.chooseImage(pkg);
  const first=h.take('/api/flash-selection');
  assert.equal(first.payload.layout_digest,'nor-live');
  const revised={...norReady,flash:{...norReady.flash,inspection:{...norReady.flash.inspection,layout_digest:'revised-live'}}};
  const poll=[...h.timers.values()][0];poll();
  h.take('/api/task?id=').resolve({task:revised});await drain();
  first.resolve({plan:{id:'outdated-catalogue',writes:[]},inspection:norReady.flash.inspection});await drain();
  h.get('fl-select').click();
  const fresh=h.take('/api/flash-selection');
  assert.equal(fresh.payload.layout_digest,'revised-live');
  assert.equal(fresh.payload.plan_id,undefined);
  assert.equal(fresh.payload.preview,true);
  fresh.resolve({plan:{id:'current-catalogue',writes:[]},inspection:revised.flash.inspection});await drain();
  const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.plan_id,'current-catalogue');assert.equal(preview.payload.layout_digest,'revised-live');
  assert.equal(preview.payload.preview,true);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('a new layout invalidates an already reviewed package plan before confirmation', async () => {
  const h=harness(), pkg={id:'reviewed-layout-package',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({plan:{id:'reviewed-catalogue',writes:[]},inspection:norReady.flash.inspection});await drain();
  h.get('fl-select').click();
  h.take('/api/flash-selection').resolve({plan:{id:'reviewed-plan',writes:[{storage:'active',partition:'opensbi',size:32768}]}});await drain();
  assert.match(h.get('fl-select').textContent,/确认包内全部/);
  const revised={...norReady,flash:{...norReady.flash,inspection:{...norReady.flash.inspection,layout_digest:'revised-live'}}};
  const poll=[...h.timers.values()][0];poll();
  h.take('/api/task?id=').resolve({task:revised});await drain();
  assert.equal(h.get('fl-select').disabled,true);
  h.get('fl-select').click();
  const fresh=h.take('/api/flash-selection');
  assert.equal(fresh.payload.layout_digest,'revised-live');
  assert.equal(fresh.payload.plan_id,undefined);
  assert.equal(fresh.payload.preview,true);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-selection' && !r.payload.preview),false);
});

test('a reviewed preview returned after the live layout changes cannot reenable an old confirmation', async () => {
  const h=harness(), pkg={id:'late-reviewed-package',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({plan:{id:'original-catalogue',writes:[]},inspection:norReady.flash.inspection});await drain();
  h.get('fl-select').click();
  const earlier=h.take('/api/flash-selection');assert.equal(earlier.payload.plan_id,'original-catalogue');
  const revised={...norReady,flash:{...norReady.flash,inspection:{...norReady.flash.inspection,layout_digest:'revised-live'}}};
  const poll=[...h.timers.values()][0];poll();
  h.take('/api/task?id=').resolve({task:revised});await drain();
  earlier.resolve({plan:{id:'outdated-reviewed-plan',writes:[{storage:'active',partition:'opensbi',size:32768}]}});await drain();
  assert.doesNotMatch(h.get('fl-select').textContent,/确认包内全部/);
  h.get('fl-select').click();
  const fresh=h.take('/api/flash-selection');
  assert.equal(fresh.payload.layout_digest,'revised-live');
  assert.equal(fresh.payload.plan_id,undefined);
  assert.equal(fresh.payload.preview,true);
});

test('waiting storage read accepts a manual firmware and requests both scopes before confirming', async () => {
  const h=harness(); h.api.open(norTarget,JSON.parse(JSON.stringify(norReady))); await drain();
  h.get('fl-cache').click(); h.chooseImage({id:'os',name:'os.zip',size:1024});
  h.take('/api/flash-selection').resolve({plan:{id:'os-catalogue',writes:[]},
    inspection:norReady.flash.inspection,payload_candidates:[]}); await drain();
  assert.equal(!!h.get('fl-firmware-local').disabled,false);
  h.get('fl-firmware-choose').click();
  h.chooseImage({id:'custom-fw',name:'nightly.tar.gz',size:100});
  h.get('fl-select').click();
  const req=h.take('/api/flash-selection');
  assert.equal(req.payload.preview,true);assert.equal(req.payload.artifact_id,'os');
  assert.equal(req.payload.firmware_artifact_id,'custom-fw');assert.equal(req.payload.plan_id,undefined);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('missing package catalogue can be explicitly reparsed and previewed without a disabled dead end', async () => {
  const h=harness(),pkg={id:'firmware-retry',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();
  h.take('/api/flash-capabilities').resolve({...capabilities,reset_after_supported:true});await drain();
  h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({error:'fixture import response lost'},502);await drain();
  assert.match(h.get('fl-status').textContent,/fixture import/);
  // Editing an option cleared the old error, leaving only the deadline and a
  // disabled preview in the former implementation.
  h.get('fl-reset-after').checked=true;h.get('fl-reset-after').emit('change');
  assert.equal(h.get('fl-select').disabled,false);
  assert.match(h.get('fl-select').textContent,/解析镜像并预览/);
  h.get('fl-select').click();const retry=h.take('/api/flash-selection');
  assert.equal(retry.payload.preview,true);assert.deepEqual(retry.payload.selections,[]);
  assert.equal(h.get('fl-select').disabled,true);
  retry.resolve({plan:{id:'retry-catalogue',verify:'if-supported',writes:[]},
    inspection:norReady.flash.inspection,payload_candidates:['opensbi','env'].map(partition=>({
      storage:'active',partition,artifact_id:pkg.id}))});await drain();
  const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.preview,true);assert.equal(preview.payload.plan_id,'retry-catalogue');
  assert.equal(preview.payload.reset_after,true);
  assert.equal(preview.payload.mode,'full');assert.deepEqual(preview.payload.selections,[]);
  preview.resolve({plan:{id:'retry-write-preview',reset_after:true,writes:[{storage:'active',partition:'opensbi',size:32}]}});await drain();
  assert.match(h.get('fl-select').textContent,/确认包内全部/);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.payload && r.url==='/api/flash-selection' && !r.payload.preview),false);
});

test('failed catalogue retries remain actionable and switching devices prevents follow-on preview', async () => {
  const h=harness(),pkg={id:'firmware-retry',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({error:'fixture import failed'},409);await drain();
  h.get('fl-select').click();h.take('/api/flash-selection').resolve({error:'fixture still failed'},409);await drain();
  assert.equal(h.get('fl-select').disabled,false);assert.match(h.get('fl-status').textContent,/fixture still failed/);
  h.get('fl-select').click();const stale=h.take('/api/flash-selection');
  h.api.open({...norTarget,target_id:'other-board'}, {...norReady,id:'other-task'});await drain();
  stale.resolve({plan:{id:'old-catalogue',writes:[]},inspection:norReady.flash.inspection,payload_candidates:[]});await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/flash-selection'||r.url==='/api/task-start'),false);
});

test('reparsing for a partition preview retains only the explicitly selected partition', async () => {
  const h=harness(),pkg={id:'firmware-retry',name:'Firmware.tar.gz',size:1024};
  h.api.open(norTarget,norReady);await drain();h.get('fl-cache').click();h.chooseImage(pkg);
  h.take('/api/flash-selection').resolve({error:'fixture import failed'},409);await drain();
  h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
  const refresh=h.take('/api/flash-selection');
  assert.equal(refresh.payload.mode,'partitions');
  refresh.resolve({plan:{id:'partition-retry-catalogue',verify:'if-supported',writes:[]},
    inspection:norReady.flash.inspection,payload_candidates:['opensbi','env'].map(partition=>({storage:'active',partition,artifact_id:pkg.id}))});await drain();
  const row=partitionRows(h)[0];choosePartitionArtifact(row, pkg.id);
  h.get('fl-select').click();
  const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.preview,true);assert.deepEqual(preview.payload.selections.map(x=>x.partition),['opensbi']);
  assert.equal(preview.payload.target_generation,'brom-original');
});

test('partition rows offer only the active package mapping, never arbitrary cached archives', async () => {
  const h=harness(), pkg={id:'package',name:'firmware.tar.gz',size:1024}, other={id:'unrelated',name:'other.zip',size:2000};
  h.api.open(board);h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[artifact,pkg,other]});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  let row=partitionRows(h)[0];
  assert.equal(row.artifactSelect.children.some(o=>o.value===pkg.id||o.value===other.id),false);
  checkPartition(row);
  h.get('fl-artifact').value=pkg.id;h.get('fl-artifact').emit('change');
  row=partitionRows(h)[0];
  assert.equal(row.artifactSelect.value,pkg.id);
  assert.match(row.artifactSelect.children.find(o=>o.value===pkg.id).textContent,/firmware.tar.gz/);
  assert.equal(row.artifactSelect.children.some(o=>o.value===other.id),false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('single selected partition receives a chosen raw file without a second selection', async () => {
  const h=harness();await open(h);let rows=partitionRows(h);
  checkPartition(rows[0]);
  h.get('fl-store').click();h.chooseImage({id:'new-file',name:'opensbi.itb',size:32});
  rows=partitionRows(h);
  assert.equal(rows[0].artifactSelect.value,'new-file');assert.equal(rows[1].artifactSelect.value,'');
  assert.equal(rows[1].checkbox.checked,false);assert.equal(h.get('fl-start').disabled,true);
});

test('partition file picker excludes packages and binds only its requested row', async () => {
  const h=harness();await open(h);let rows=partitionRows(h);
  rows[1].chooseFile.click();assert.equal(h.imagePicker().fileOnly,true);assert.equal(h.imagePicker().partition,'rootfs');
  assert.throws(()=>h.chooseImage({id:'bad',name:'firmware.tar.gz'}),/整包请在镜像来源中导入/);
  h.chooseImage({id:'replacement',name:'rootfs.ext4',size:32});rows=partitionRows(h);
  assert.equal(rows[1].artifactSelect.value,'replacement');assert.equal(rows[1].checkbox.checked,true);
  assert.equal(rows[0].artifactSelect.value,'');assert.equal(rows[0].checkbox.checked,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('an image catalogue entry without a cached ID cannot replace a flash draft', async () => {
  const h = harness(); await open(h);
  const source = {id:'staged-package', name:'Debian-K3.tar.gz', size:1024};
  h.get('fl-store').click(); h.chooseImage(source);
  h.get('fl-store').click();
  assert.throws(() => h.chooseImage({name:'Bianbu-K3.tar.gz', url:'https://images.example.test/Bianbu-K3.tar.gz'}), /镜像尚未准备好/);
  assert.equal(h.get('fl-artifact').value, source.id);
  assert.equal(h.requests.some(request => request.url === '/api/task-start'), false);
});

test('a raw file is not automatically duplicated into multiple selected partitions', async () => {
  const h=harness();await open(h);const rows=partitionRows(h);
  rows.forEach(row=>checkPartition(row));
  h.get('fl-store').click();h.chooseImage({id:'new-raw',name:'payload.bin',size:32});
  assert.equal(partitionRows(h).some(row=>row.artifactSelect.value==='new-raw'),false);
});

test('choosing a new source file replaces the package when no partition override is selected', async () => {
  const h=harness();await open(h);h.get('fl-store').click();h.chooseImage({id:'package',name:'firmware.tar.gz',size:1024});
  h.get('fl-store').click();h.chooseImage({id:'new-source',name:'opensbi.itb',size:512});
  assert.equal(h.get('fl-artifact').value,'new-source');assert.match(h.get('fl-source-summary').textContent,/opensbi.itb/);
  assert.equal(h.get('fl-mode').value,'partitions');
});

test('a per-partition raw override keeps the source package for the other partition mappings', async () => {
  const h=harness(), pkg={id:'package',name:'firmware.tar.gz',size:1024};
  h.api.open(board);h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[pkg]});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.get('fl-mode').value='partitions';h.get('fl-artifact').value=pkg.id;h.get('fl-artifact').emit('change');
  partitionRows(h).forEach(row=>checkPartition(row));
  partitionRows(h)[1].chooseFile.click();h.chooseImage({id:'override',name:'rootfs.ext4',size:32});
  const rows=partitionRows(h);
  assert.equal(h.get('fl-artifact').value,pkg.id);assert.equal(rows[0].artifactSelect.value,pkg.id);assert.equal(rows[1].artifactSelect.value,'override');
});

test('flash preview pins exact storage/partition and upload reference, never a host command', async () => {
  const h = harness(); await open(h);
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  const rows = partitionRows(h);
  assert.match(rows[0].node.textContent, /eMMC \/ rootfs/); assert.match(rows[1].node.textContent, /SD \/ rootfs/);
  choosePartitionArtifact(rows[1], artifact.id);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.deepEqual(preview.payload.selections, [{storage: 'disk-b', partition: 'rootfs-b', artifact_id: artifact.id}]);
  assert.equal(preview.payload.binding_revision, 7); assert.equal(preview.payload.mode, 'partitions');
  assert.equal('argv' in preview.payload, false); assert.equal('path' in preview.payload, false);
  preview.resolve({plan: {id: 'plan-1', binding_revision: 7, digest: 'fixed', write_layout: false,
    writes: [{storage: 'disk-b', partition: 'rootfs-b', size: 32, sha256: artifact.sha256}]}}); await drain();
  assert.match(h.get('fl-preview').textContent, /disk-b.*rootfs-b/);
  assert.doesNotMatch(h.get('fl-preview').textContent, /将修改分区布局/);
  assert.equal(h.get('fl-start').disabled, false);
  h.get('fl-verify').value = 'required'; h.get('fl-verify').emit('change');
  assert.equal(h.get('fl-start').disabled, true, 'changing intent invalidates preview');
});

test('changes dispatched on a detached partition cannot alter the next board’s reviewed write scope', async () => {
  const h = harness(); await open(h);
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  const retired = partitionRows(h)[0];
  choosePartitionArtifact(retired, artifact.id);
  retired.chooseFile.click();
  assert.equal(h.imagePicker().partition, 'rootfs');

  const alternate = {...artifact, id:'new-board-replacement', name:'replacement.bin'};
  h.api.open({...board, key:'board-2', serial:'SN-2'});
  h.take('/api/flash-capabilities').resolve({...capabilities, artifacts:[artifact,alternate], storages:[capabilities.storages[1]]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  const [active] = partitionRows(h);
  assert.ok(!h.get('fl-partitions').children.includes(retired.node));
  assert.equal(active.checkbox.checked, false);
  choosePartitionArtifact(active, alternate.id);
  assert.equal(active.artifactSelect.value, alternate.id);

  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.deepEqual(preview.payload.selections, [{storage:'disk-b', partition:'rootfs-b', artifact_id:alternate.id}]);
  preview.resolve({plan:{id:'new-board-plan',writes:[{storage:'disk-b',partition:'rootfs-b',size:32}]}}); await drain();
  assert.equal(h.get('fl-start').disabled, false);
  checkPartition(retired, false);
  retired.artifactSelect.value = ''; retired.artifactSelect.emit('change');
  assert.throws(() => h.chooseImage({...artifact,id:'stale-image-picker-result'}), /当前设备或任务状态已变化/);
  assert.equal(partitionRows(h)[0].checkbox.checked, true);
  assert.equal(partitionRows(h)[0].artifactSelect.value, alternate.id);
  assert.equal(h.get('fl-start').disabled, false, 'an obsolete change cannot invalidate the current preview');
  assert.equal(h.requests.some(request => request.url === '/api/task-start'), false);
});

test('EC has a peer medium section for both retained firmware and a planned update', async () => {
  for (const [options, label] of [[{skip_ec:true},'本次保留'],[{ec:{state:'selected',version_text:'v2'}},'将更新']]) {
    const h = harness(); await open(h);
    h.get('fl-plan').click();
    h.take('/api/flash-plan').resolve({plan:{id:'media', ...options,
      writes:[{storage:'disk-b',partition:'rootfs',size:32}]}});
    await drain();
    const sections = h.get('fl-preview').children.filter(node => node.className === 'fl-projection');
    assert.match(sections[1].textContent,/EC · 控制器固件/);
    assert.ok(sections[1].textContent.includes(label));
    if (options.ec) assert.match(sections[1].textContent,/包内版本 · v2/);
  }
});

test('full package explains NOR mapping and GPT replacement under the affected medium', async () => {
  const h = harness(); await open(h);
  h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'dual',writes:[
    {component:'Firmware',storage:'NOR',target:'fsbl',size:128},
    {component:'OS',storage:'nvme:0',target:'gpt',kind:'layout'}],
    warnings:['Firmware: 本次不写分区表；擦除风险限定在所选 NOR 分区内。',
      'OS: 将覆盖目标系统盘的 GPT，旧分区可能无法访问。确认新分区表后再写入包内系统分区。']}});
  await drain();
  const media = h.get('fl-preview').children.filter(el=>el.className==='fl-projection');
  assert.match(media[0].textContent,/NOR.*仅擦除所选 NOR 分区/);
  assert.match(media[1].textContent,/nvme:0.*重写 GPT 分区表.*原分区可能无法访问/);
  assert.doesNotMatch(h.get('fl-preview').textContent,/本次不写分区表/);
});

test('full-image preview shows OS payload facts as text under the matching write', async () => {
  const h = harness(); await open(h);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  const content = {format: 'ext4', version: 'Bianbu 2.3.5 · 20260908194336', version_state: 'identified',
    filesystem: {type: 'ext4', label: '<b>rootfs</b>'}, kernels: [
      {release: '6.6.63', build:'#5.4.3.2', build_info:'SMP PREEMPT_DYNAMIC Tue Jan  2 09:00:00 UTC 2024'}, {release:'6.6.62'}],
    boot: {loader: 'GRUB 2.14', entries: ['/boot/vmlinuz-6.6.63']},
    partitions: [{index: 1, name: 'esp', size: 4096, filesystem: {type: 'fat32'}, versions: [{value: 'GRUB 2.14'}]},
      {index: 2, name:'bootfs', size:4096, versions:[{value:'Linux 6.6.63 #8'}],
        kernels:[{release:'6.6.63',build:'#8',build_info:'SMP'}]}]};
  preview.resolve({plan: {id: 'plan-os', binding_revision: 7, digest: 'fixed', write_layout: false,
    writes: [{storage: 'disk-b', partition: 'rootfs-b', size: 32, sha256: artifact.sha256}],
    payload_metadata: [{storage: 'disk-b', partition: 'rootfs-b', sha256: 'f'.repeat(64), content:{...content,version:'wrong-digest-version'}},
                       {storage: 'disk-b', partition: 'rootfs-b', sha256: artifact.sha256, content}]}}); await drain();
  const text = h.get('fl-preview').textContent;
  assert.match(text, /Bianbu 2\.3\.5 · 20260908194336/);
  assert.match(text, /内核 · 6\.6\.63 #5\.4\.3\.2 SMP PREEMPT_DYNAMIC Tue Jan  2 09:00:00 UTC 2024/);
  assert.match(text, /内核 · 6\.6\.62/); assert.match(text, /引导程序 · GRUB 2\.14/);
  assert.match(text, /文件系统 · ext4 · <b>rootfs<\/b>/, 'payload labels stay literal text');
  assert.match(text, /磁盘分区 · 2/); assert.match(text, /esp · .* · fat32 · GRUB 2\.14/);
  assert.match(text, /bootfs · .* · Linux 6\.6\.63 #8 SMP/);
  assert.equal(text.split('Linux 6.6.63 #8').length, 2);
  assert.doesNotMatch(text, /wrong-digest-version/, 'metadata for a different digest is ignored');
});

test('mirror deletion confirms the exact artifact, preserves cancelled previews and removes only its id', async () => {
  const h = harness(); h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,
    artifacts: [artifact, {...artifact, id:'same-name-other-image'}]}); await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'before-delete',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}); await drain();
  h.get('fl-delete').click();
  assert.equal(h.get('fl-delete-field').hidden, false);
  assert.equal(h.get('fl-delete-cancel').focused,true);
  assert.equal(h.get('fl-delete').attributes['aria-expanded'],'true');
  assert.match(h.get('fl-delete-name').textContent, /image.bin.*32 B.*SHA-256/);
  assert.ok(h.get('fl-delete-name').textContent.includes(artifact.sha256));
  assert.equal(h.requests.some(r=>r.url==='/api/artifact-delete'), false);
  h.get('fl-delete-cancel').click();
  assert.equal(h.get('fl-delete-field').hidden, true);
  assert.equal(h.get('fl-start').disabled, false, 'cancel keeps the reviewed plan');
  h.get('fl-delete').click(); h.get('fl-delete-confirm').click();
  assert.equal(h.get('fl-start').disabled, true, 'a deletion invalidates all cached client previews');
  assert.equal(h.get('fl-delete').disabled, true);
  const request=h.take('/api/artifact-delete');
  assert.equal(request.payload.id, artifact.id); assert.equal(request.payload.serial, board.serial);
  assert.equal('path' in request.payload, false);
  h.get('fl-delete-confirm').click(); assert.equal(h.requests.some(r=>r.url==='/api/artifact-delete'),false);
  request.resolve({ok:true,artifact:{...artifact,state:'deleted'},image_cache:{status:'retained'}}); await drain();
  assert.match(h.get('fl-status').textContent,/镜像已删除.*解包缓存仍在使用/);
  assert.equal(h.get('fl-artifact').children.some(option=>option.value===artifact.id),false);
  assert.equal(h.get('fl-artifact').children.some(option=>option.value==='same-name-other-image'),true);
  assert.equal(h.get('fl-delete').disabled,true);
});

test('clearing the image draft leaves both cached packages available', async () => {
  const h = harness(new Map()); await open(h);
  const fw = {id:'firmware',name:'Debian-13-Firmware-K3-202611161333.tar.gz',size:200};
  const os = {id:'system',name:'Debian-13-GNOME-K3-202611161345.tar.gz',size:2048,firmware:fw};
  h.get('fl-store').click(); h.chooseImage(os);
  h.get('fl-source-clear').click();
  assert.equal(h.get('fl-artifact').value,'');
  assert.equal(h.get('fl-firmware').value,'');
  assert.equal(h.get('fl-artifact').children.some(option => option.value === os.id),true);
  assert.equal(h.get('fl-artifact').children.some(option => option.value === fw.id),true);
  assert.equal(h.requests.some(request => request.url === '/api/artifact-delete'),false);
});

test('ordinary flash can promote the companion to the only NOR image', async () => {
  const h = harness(); await open(h);
  const fw = {id:'firmware',name:'Debian-13-Firmware-K3-202611161333.tar.gz',size:200};
  const os = {id:'system',name:'Debian-13-GNOME-K3-202611161345.tar.gz',size:2048,firmware:fw};
  h.get('fl-store').click(); h.chooseImage(os);
  h.get('fl-target-storage').value = 'scsi:0';
  assert.equal(h.get('fl-firmware-only').disabled,false);
  h.get('fl-firmware-only').click();
  assert.equal(h.get('fl-artifact').value,fw.id);
  assert.equal(h.get('fl-firmware').value,'');
  assert.equal(h.get('fl-firmware-only-note').hidden,false);
  assert.equal(h.get('fl-target-storage-field').hidden,true);
  h.get('fl-plan').click();
  const review = h.take('/api/flash-plan');
  assert.equal(review.payload.artifact_id,fw.id);
  assert.equal(review.payload.mode,'full');
  assert.equal('target_storage' in review.payload,false);
  assert.equal('firmware_artifact_id' in review.payload,false);
  assert.equal(h.requests.some(request => request.url === '/api/task-start'),false);
});

test('artifact deletion handles active-task races and lost responses without retrying', async () => {
  const h=harness(); await open(h);
  h.get('fl-delete').click();h.get('fl-delete-confirm').click();
  h.take('/api/artifact-delete').resolve({ok:false,error:'artifact is owned by an active task'},409); await drain();
  assert.match(h.get('fl-status').textContent,/任务结束后才能删除/);
  assert.equal(h.get('fl-artifact').children.some(option=>option.value===artifact.id),true);
  h.get('fl-delete').click();h.get('fl-delete-confirm').click();
  h.take('/api/artifact-delete').reject(new Error('response lost')); await drain();
  assert.match(h.get('fl-status').textContent,/删除结果未确认/);
  assert.equal(h.requests.some(r=>r.url==='/api/artifact-delete'),false);
  assert.equal(h.get('fl-start').disabled,true);
  h.api.open(board,{id:'busy-flash',kind:'flash',state:'running',progress:{phase:'writing'},flash:{}});await drain();
  assert.equal(h.get('fl-delete').disabled,true);
  h.get('fl-delete').click(); assert.equal(h.get('fl-delete-field').hidden,true);
});

test('a changed artifact or device cancels delete confirmation and stale deletion cannot update the new panel', async () => {
  const h=harness();await open(h);
  h.get('fl-delete').click();h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-delete-field').hidden,true);
  h.get('fl-delete-confirm').click();assert.equal(h.requests.some(r=>r.url==='/api/artifact-delete'),false);
  h.get('fl-delete').click();h.get('fl-delete-confirm').click();const request=h.take('/api/artifact-delete');
  h.api.open({key:'other-board',serial:'OTHER'});
  h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[{...artifact,id:'other-artifact'}]});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  request.resolve({ok:true,artifact:{...artifact,state:'deleted'}});await drain();
  assert.equal(h.get('fl-artifact').children.some(option=>option.value==='other-artifact'),true);
  assert.doesNotMatch(h.get('fl-status').textContent,/镜像已删除/);
});

test('flash task survives panel close and refresh restores observation without replay', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan: {id: 'plan-1', digest: 'fixed', binding_revision: 7,
    writes: [{storage: 'disk-a', partition: 'rootfs-a', size: 32}]}}); await drain();
  h.get('fl-start').click(); const submit = h.take('/api/task-start');
  assert.equal(submit.payload.kind, 'flash'); assert.equal(submit.payload.plan_id, 'plan-1');
  assert.equal('connection_id' in submit.payload, false, 'board task does not invent a UART generation');
  assert.ok(submit.payload.request_id);
  const current = {id: 'flash-task', kind: 'flash', state: 'running', progress: {phase: 'writing', done: 4, total: 32}, flash: {request_id: submit.payload.request_id}};
  submit.resolve({task: current}); await drain();
  h.take('/api/flash-events').resolve({events: [{seq: 1, phase: 'writing', done: 4, total: 32}], next_after: 1}); await drain();
  h.get('fl-close').click(); assert.equal(h.get('flash-dialog').open, false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-cancel'), false);
  const fresh = harness(); fresh.api.open(board); fresh.take('/api/flash-capabilities').resolve(capabilities); await drain();
  fresh.take('/api/tasks').resolve({tasks: [current]}); await drain();
  assert.match(fresh.get('fl-task-id').textContent, /flash-task/);
  assert.equal(fresh.requests.some(entry => entry.url === '/api/task-start'), false);
  assert.equal(fresh.get('fl-progress').value, 4);
});

test('lost flash submission locks start and queries original request rather than replaying', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan: {id: 'plan-1', writes: [{storage: 'disk-a', size: 32}]}}); await drain();
  h.get('fl-start').click(); const request = h.take('/api/task-start'); request.reject(new Error('network lost')); await drain();
  assert.equal(h.get('fl-start').disabled, true); assert.equal(h.get('fl-recover').hidden, false);
  assert.ok(partitionRows(h).every(row=>row.checkbox.disabled&&row.artifactSelect.disabled));
  assert.equal(h.get('fl-all-partitions').disabled,true);
  h.get('fl-start').click(); assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
  h.get('fl-recover').click();
  const lookup = h.take('/api/task?request_id=');
  const query = new URL(lookup.url, 'http://test').searchParams;
  assert.equal(query.get('request_id'), request.payload.request_id);
  assert.equal(query.get('serial'), board.serial);
  assert.equal(h.get('fl-recover').disabled, true);
  h.get('fl-recover').click();
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/task?request_id=')), false);
  lookup.resolve({task: {id: 'original', kind: 'flash', state: 'completed', request_id:request.payload.request_id,
    progress: {}, result: {write_result: 'written', verify_result: 'unsupported', boot_result: 'not-requested'}}}); await drain();
  assert.match(h.get('fl-results').textContent, /写入完成.*不支持回读校验/);
  assert.equal(h.get('fl-recover').hidden, true);
});

test('SSH restore progress and receipts stay separate from successful disk writes', async () => {
  for (const [status, phase, label] of [
    ['waiting','waiting-ssh-restore','等待新系统启动'], ['restoring','restoring-ssh-key','正在恢复'],
    ['verified','','已恢复并验证'], ['failed','','恢复失败'], ['unconfirmed','','恢复结果待核对'], ['skipped','','已跳过'],
  ]) {
    const h = harness();
    const restore = {status, message:'fixture-' + status, channel:'adb'};
    const task = {id:'ssh-after-flash', kind:'flash', state:phase ? 'running' : 'completed', progress:{phase},
      flash:{ssh_key_restore:phase ? restore : {status:'waiting'}}, result:{write_result:'written', verify_result:'verified',
        ssh_key_restore:phase ? undefined : restore}};
    h.api.open(board, task);
    h.take('/api/flash-capabilities').resolve(capabilities); await drain();
    if (phase) assert.ok(h.get('fl-progress-text').textContent.includes(label));
    const results = h.get('fl-results').textContent;
    assert.match(results, /写入完成.*校验通过.*刷机后免密登录/);
    assert.ok(results.includes(label + ' · USB ADB · fixture-' + status), results);
    assert.equal(h.requests.some(item => item.url === '/api/task-start'), false);
  }
});

test('ordinary flash rejects a mismatched admission receipt and keeps the original request recoverable', async () => {
  const h = harness(new Map()); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'original-plan', writes:[{storage:'disk-a', size:32}]}}); await drain();
  h.get('fl-start').click(); const request = h.take('/api/task-start');
  request.resolve({task:{id:'unrelated-task', kind:'flash', state:'running', request_id:'different-request'}});
  await drain();
  assert.equal(h.get('fl-start').disabled,true);
  assert.equal(h.get('fl-recover').hidden,false);
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/flash-events')),false);
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task:{id:'wrong-lookup',kind:'flash',state:'running',request_id:'wrong-request'}});
  await drain();
  assert.equal(h.get('fl-recover').hidden,false);
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/flash-events')),false);
  h.get('fl-recover').click();
  h.take('/api/task?request_id=').resolve({task:{id:'original-task', kind:'flash', state:'running',
    flash:{request_id:request.payload.request_id}, progress:{phase:'writing', done:4,total:32}}});
  await drain();
  assert.match(h.get('fl-task-id').textContent, /original-task/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('stale capabilities and events cannot replace a different board panel', async () => {
  const h = harness(); h.api.open(board); const old = h.take('/api/flash-capabilities');
  h.api.open({key: 'board-2', serial: 'SN-2', label: 'Second'}); const next = h.take('/api/flash-capabilities');
  next.resolve({...capabilities, artifacts:[{...artifact, name:'second-board.img'}]}); await drain(); h.take('/api/tasks').resolve({tasks: []}); await drain();
  old.resolve({...capabilities, artifacts:[{...artifact, name:'old-board.img'}]}); await drain();
  assert.match(h.get('fl-artifact').textContent, /second-board/);
  assert.doesNotMatch(h.get('fl-artifact').textContent, /old-board/);
});

test('unknown live layout explicitly prepares once then previews selected writes in the original task', async () => {
  const h = harness(); await open(h); h.get('fl-mode').value = 'partitions'; h.get('fl-plan').click();
  const draft = h.take('/api/flash-plan'); assert.deepEqual(draft.payload.selections, []);
  draft.resolve({plan: {id: 'intent-1', ready: false, writes: [], pending_checks: ['live layout']}}); await drain();
  assert.equal(h.get('fl-start').textContent, '准备刷机环境并读取布局');
  h.get('fl-start').click(); h.take('/api/task-start').resolve({task: {id: 'prepared-task', kind: 'flash', state: 'running',
    progress: {phase: 'awaiting-selection'}, flash: {inspection: {layout_digest: 'layout-live', storages: capabilities.storages}}}}); await drain();
  assert.equal(h.get('fl-select').hidden, false); assert.equal(h.get('fl-start').disabled, true);
  const row = partitionRows(h)[0]; choosePartitionArtifact(row, artifact.id);
  h.get('fl-select').click(); const preview = h.take('/api/flash-selection');
  assert.equal(preview.payload.id, 'prepared-task'); assert.equal(preview.payload.preview, true);
  assert.equal(preview.payload.layout_digest, 'layout-live'); assert.equal('request_id' in preview.payload, false);
  preview.resolve({plan: {id: 'selected-plan', write_layout: false, writes: [{storage: 'disk-a', partition: 'rootfs-a', size: 32}]}}); await drain();
  assert.equal(h.get('fl-select').textContent, '确认分区并继续');
  h.get('fl-select').click(); const resume = h.take('/api/flash-selection');
  assert.equal(resume.payload.id, 'prepared-task'); assert.equal(resume.payload.plan_id, 'selected-plan');
  assert.ok(resume.payload.request_id); assert.equal('selections' in resume.payload, false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('empty final write scope cannot be submitted and capability failure preserves useful error', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan: {id: 'empty', writes: []}}); await drain();
  assert.equal(h.get('fl-start').disabled, true); assert.match(h.get('fl-status').textContent, /缺少写入范围/);
  const denied = harness(); denied.api.open(board);
  denied.take('/api/flash-capabilities').resolve({supported: false, reason: 'Executor not configured'}); await drain();
  assert.equal(denied.get('fl-plan').disabled, true); assert.equal(denied.get('fl-files').disabled, false);
});

test('image upload uses bounded artifact chunks and seals before offering a preview', async () => {
  const h = harness(); await open(h);
  const bytes = Uint8Array.from([0, 255, 13, 10]);
  h.get('fl-files').files = [{name: 'payload.bin', size: bytes.length,
    slice: () => ({arrayBuffer: async () => bytes.buffer})}];
  h.get('fl-files').emit('change'); const create = h.take('/api/artifact-create');
  assert.deepEqual(create.payload, {key: 'board-1', serial: 'SN-1', actor: 'web', name: 'payload.bin', size: 4});
  create.resolve({artifact: {id: 'new-image'}}); await drain();
  const append = h.take('/api/artifact-append'); assert.equal(append.payload.data_b64, 'AP8NCg==');
  assert.equal(append.payload.offset, 0); assert.equal(h.get('fl-plan').disabled, true);
  append.resolve({artifact: {received: 4}}); await drain();
  h.take('/api/artifact-seal').resolve({artifact: {id: 'new-image', name: 'payload.bin', size: 4, sha256: 'b'.repeat(64)}}); await drain();
  assert.equal(h.get('fl-artifact').value, 'new-image'); assert.equal(h.get('fl-plan').disabled, false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false, 'staging never writes board storage');
});

test('uploading an OS and firmware together keeps the OS selected through preview', async () => {
  const h = harness(); await open(h);
  const bytes = new Uint8Array([1, 2, 3, 4]);
  const system = {id:'uploaded-os', name:'Debian-13-GNOME-K3.tar.gz', size:bytes.length, sha256:'a'.repeat(64)};
  const firmware = {id:'uploaded-fw', name:'Debian-13-Firmware-K3.tar.gz', size:bytes.length, sha256:'b'.repeat(64)};
  h.get('fl-files').files = [system, firmware].map(({name, size}) => ({name, size,
    slice: () => ({arrayBuffer: async () => bytes.buffer})}));
  h.get('fl-files').emit('change');
  for (const expected of [system, firmware]) {
    const create = h.take('/api/artifact-create');
    assert.equal(create.payload.name, expected.name);
    create.resolve({artifact:{id:expected.id}}); await drain();
    h.take('/api/artifact-append').resolve({artifact:{received:expected.size}}); await drain();
    h.take('/api/artifact-seal').resolve({artifact:expected}); await drain();
  }
  assert.equal(h.get('fl-artifact').value, system.id);
  assert.equal(h.get('fl-firmware').value, firmware.id);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.artifact_id, system.id);
  assert.equal(preview.payload.firmware_artifact_id, firmware.id);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('event cursors resume without replay and untrusted event text remains text', async () => {
  const h = harness(); const current = {id: 'cursor-task', kind: 'flash', state: 'running', progress: {phase: 'writing'}, flash: {}};
  h.api.open(board, current); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  const first = h.take('/api/flash-events'); assert.match(first.url, /after=0/);
  first.resolve({events: [{seq: 2, phase: 'writing', message: '<img src=x onerror=bad()>'}], next_after: 2}); await drain();
  assert.match(h.get('fl-events').textContent, /<img src=x onerror=bad\(\)>/);
  assert.equal(h.get('fl-events').childElementCount, 0, 'events never become HTML');
  const poll = Array.from(h.timers.values())[0]; h.timers.clear(); poll();
  h.take('/api/task?id=cursor-task').resolve({task: {...current, state: 'completed', result: {write_result: 'written'}}}); await drain();
  assert.match(h.take('/api/flash-events').url, /after=2/);
});

test('switching boards aborts the old live flash event request', async () => {
  const h = harness();
  const current = {id: 'previous-board-task', kind: 'flash', state: 'running', flash: {}};
  h.api.open(board, current);
  h.take('/api/flash-capabilities').resolve(capabilities);
  await drain();
  const oldEvents = h.take('/api/flash-events?id=previous-board-task');
  h.api.open({key: 'another-board', serial: 'ANOTHER'}, null, false);
  assert.equal(oldEvents.options.signal.aborted, true);
  oldEvents.resolve({events:[{cursor:1, event:'command', command:'stale output'}], next_after:1});
  await drain();
  assert.doesNotMatch(h.get('fl-events').textContent, /stale output/);
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/task-start')), false);
});

test('slow event pages keep their cursor when task polling reaches the terminal state', async () => {
  const h = harness();
  const current = {id:'slow-events', kind:'flash', state:'running', progress:{phase:'writing'}, flash:{}};
  h.api.open(board, current);
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  const first = h.take('/api/flash-events?id=slow-events&after=0');
  for (const state of ['running', 'completed']) {
    const poll = [...h.timers.values()][0];
    h.timers.clear(); poll();
    h.take('/api/task?id=slow-events').resolve({task:{...current, state}}); await drain();
    assert.equal(h.requests.some(request => request.url.startsWith('/api/flash-events')), false);
  }
  first.resolve({events:[{cursor:1, event:'executor-start', invocation:'slow-executor'}], next_after:1, has_more:true});
  await drain();
  h.take('/api/flash-events?id=slow-events&after=1').resolve({
    events:[{cursor:2, event:'executor-end', invocation:'slow-executor'}], next_after:2,
  }); await drain();
  h.take('/api/flash-events?id=slow-events&after=2').resolve({
    events:[{cursor:3, event:'executor-error', invocation:'final-check'}], next_after:3,
  }); await drain();
  const shown = h.get('fl-events').textContent;
  assert.match(shown, /executor-start[\s\S]*executor-end[\s\S]*final-check/);
  assert.equal((shown.match(/executor-start/g) || []).length, 1);
  assert.equal(h.requests.some(request => request.url.startsWith('/api/flash-events')), false);
});

test('URL flash retains independent archive and partition progress through interleaved events', async () => {
  const h = harness();
  const current = {id:'active-stream',kind:'flash',state:'running',
    flash:{operation:'stream'},progress:{phase:'streaming-image',done:40,total:100}};
  h.api.open(board,current);
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/flash-events').resolve({events:[
    {cursor:1,event:'progress',phase:'streaming-image',done:20,total:100},
    {cursor:2,event:'progress',phase:'writing-nor',partition:'rootfs',total:500},
    {cursor:3,event:'progress',phase:'streaming-image',done:40,total:100}
  ],next_after:3}); await drain();
  assert.equal(h.get('fl-stream-progress').hidden,false);
  assert.equal(h.get('fl-progress').hidden,true);
  assert.match(h.get('fl-stream-read-count').textContent,/40%/);
  assert.match(h.get('fl-stream-write-title').textContent,/rootfs/);
  assert.match(h.get('fl-stream-write-count').textContent,/0 B \/ 500 B/);
  const readMeter = h.get('fl-stream-read-bar'), writeMeter = h.get('fl-stream-write-bar');
  const poll = Array.from(h.timers.values())[0];
  h.timers.clear(); poll();
  h.take('/api/task?id=active-stream').resolve({task:{...current,progress:{phase:'streaming-image',done:60,total:100,
    stream:{read:{phase:'streaming-image',done:60,total:100},
      write:{phase:'writing',partition:'rootfs',done:200,total:500,bytes_per_second:50}}}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-stream-read-bar'),readMeter,'the archive meter is stable across task polls');
  assert.equal(h.get('fl-stream-write-bar'),writeMeter,'the write meter is stable when the current partition changes');
  assert.match(h.get('fl-stream-read-count').textContent,/60%/);
  assert.match(h.get('fl-stream-write-count').textContent,/200 B \/ 500 B/);
  assert.match(h.get('fl-stream-write-rate').textContent,/50 B\/s.*本分区预计剩余 6 秒/);
});

test('URL flash estimates NOR erase and write time while preserving acknowledged bytes', async () => {
  const started = 1700000000000;
  let now = started + 12000;
  const h = harness(undefined, {}, () => now);
  const current = {id:'stream-nor',kind:'flash',state:'running',flash:{operation:'stream'},
    progress:{phase:'writing-nor',stream:{write:{phase:'writing-nor',partition:'uboot',
      done:0,total:3*1024**2,step_started_ms:started}}}};
  h.api.open(board, current);
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.match(h.get('fl-stream-write-title').textContent, /写入 NOR · uboot/);
  assert.match(h.get('fl-stream-write-rate').textContent, /已用 12 秒.*本分区预计剩余 31 秒/);
  assert.equal(h.get('fl-stream-write-bar').value, 0);
  now = started + 51000;
  const poll = Array.from(h.timers.values())[0];
  h.timers.clear(); poll();
  const write = {...current.progress.stream.write,done:1024**2};
  h.take('/api/task?id=stream-nor').resolve({task:{...current,progress:{...current.progress,stream:{write}}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.match(h.get('fl-stream-write-rate').textContent, /等待板卡确认/);
  assert.equal(h.get('fl-stream-write-bar').value, 1024**2);
});

test('completed URL flash drains all trace pages and shows commands and skipped firmware', async () => {
  const h = harness();
  h.api.open(board, {id:'finished-stream',kind:'flash',state:'completed',progress:{phase:'preparing-loader'},
    flash:{operation:'stream'},result:{write_result:'completed'}});
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/flash-events').resolve({events:[{cursor:1,event:'command',command:'download:00000400',status:'issuing'},
    {cursor:2,event:'command',command:'download:00000400',status:'DATA'}],has_more:true,next_after:2});
  await drain();
  const next = h.take('/api/flash-events'); assert.match(next.url, /after=2/);
  next.resolve({events:[{cursor:3,event:'command',command:'download:00000400',status:'OKAY'},
    {cursor:4,event:'firmware-skipped',partition:'partition_nor.json'}],next_after:4});
  await drain();
  assert.deepEqual(h.get('fl-events').textContent.split('\n'), [
    '1 · Fastboot download:00000400 · DATA → OKAY',
    '2 · 包内 NOR 固件已跳过 · partition_nor.json',
  ]);
  assert.doesNotMatch(h.get('fl-task-id').textContent, /preparing-loader/);
});

test('URL flash separates the last partition write from archive reads and flags an unconfirmed Fastboot block', async () => {
  const error = 'URL flash executor failed（诊断 0123456789ab）: protocol-failed';
  const write = {phase:'writing', partition:'rootfs', done:496*1024**2, total:8*1024**3};
  const task = {id:'stream-block',kind:'flash',state:'failed',error,flash:{operation:'stream',
    write_result:'partial-or-unknown',verify_result:'not-completed',cleanup_confirmed:true},
    progress:{phase:'streaming-image',done:300,total:2300,stream:{write}}};
  for (const scenario of ['pending','bulk','complete','other','truncated','limit','recovery']) {
    const h = harness();
    h.api.open(board, {...task,flash:{...task.flash,recovery_required:scenario === 'recovery'}});
    h.take('/api/flash-capabilities').resolve(capabilities); await drain();
    const command = {event:'command',operation:'stream-flash',command:'download:08000000',invocation:'same'};
    h.take('/api/flash-events').resolve({events:[{...command,cursor:1,status:'issuing'},
      {...command,cursor:2,status:'DATA'}],has_more:true,next_after:2}); await drain();
    assert.equal(h.get('fl-key-command-list').textContent, '');
    const events = [{event:'progress',phase:'streaming-image',done:300,total:2300,cursor:3}];
    if (scenario === 'complete') events.push({...command,cursor:4,status:'OKAY'});
    if (scenario === 'limit') events.push({event:'command-limit',cursor:4});
    events.push({event:'executor-error', operation:'stream-flash', invocation:scenario === 'other' ? 'different' : 'same',
      ...(scenario === 'bulk' ? {boundary:'usb-bulk-write'} : {}), code:'protocol-failed', diagnostic_id:'0123456789ab',cursor:5});
    h.take('/api/flash-events').resolve({events,next_after:5,truncated_before:scenario === 'truncated' ? 3 : 0}); await drain();
    assert.match(h.get('fl-results').textContent,/最近写入进度.*rootfs.*520093696 B.*8589934592 B/);
    assert.ok(h.get('fl-task-status').textContent.includes(error));
    assert.match(h.get('fl-task-status').textContent,scenario === 'recovery' ? /请先处理恢复占用/ : /重新进入下载模式/);
    const list = h.get('fl-key-command-list').textContent;
    if (scenario === 'bulk') assert.match(list,/download:08000000.*USB 数据发送失败/);
    else if (scenario === 'pending' || scenario === 'recovery') assert.match(list,/download:08000000.*DATA.*未收到传输完成应答/);
    else assert.equal(list,'');
    assert.match(h.get('fl-events').textContent,/executor-error.*protocol-failed.*0123456789ab/);
    assert.doesNotMatch(h.get('fl-events').textContent,/未收到传输完成应答|USB 数据发送失败/);
    assert.ok(h.paths.every(path => !path.startsWith('/api/task-start')));
  }
});

test('current run shows writes in order and keeps bulk probes in the collapsed protocol log', async () => {
  let copied;
  const h = harness(null, {copyText(value, silent) { assert.equal(silent, true); copied = value; return true; }});
  h.api.open(board, {id:'current-run',kind:'flash',state:'failed',created:1795500000,
    error:'flashing executor reported failure（诊断 3317962e9872）: protocol-failed',
    progress:{phase:'writing',component:'Firmware',partition:'uboot'},
    flash:{operation:'normal',write_result:'unknown'}});
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  const read = {event:'command',operation:'storage-inventory',command:'getvar:version',status:'issuing'};
  const names=['oem ec:flash', ...Array.from({length:9},(_,i) => 'flash:part'+i),'UCmd:mtd erase uboot 0 329000'];
  const operations=names.flatMap((command,i) => {
    const event={event:'command',operation:'execute',command};
    return [{...event,cursor:3+i*2,status:'issuing'},{...event,cursor:4+i*2,status:i===names.length-1?'read-error':'OKAY'}];
  });
  h.take('/api/flash-events').resolve({events:[{...read,cursor:1},{...read,cursor:2,status:'OKAY'},...operations],
    next_after:operations.at(-1).cursor}); await drain();
  assert.match(h.get('fl-task-id').textContent,/任务 ID current-run/);
  assert.match(h.get('fl-event-summary').textContent,/读取与核对.*写入分区/);
  assert.deepEqual(h.get('fl-key-command-list').children.map(row=>row.children[0].textContent),names.map(name=>'Fastboot '+name));
  assert.match(h.get('fl-key-command-list').children.at(-1).textContent,/uboot.*未收到完整应答/);
  assert.doesNotMatch(h.get('fl-key-command-list').textContent,/getvar/);
  assert.match(h.get('fl-events').textContent,/getvar:version/);
  assert.equal(h.get('fl-event-raw').open,false);
  assert.match(h.get('fl-task-status').textContent,/NOR 分区写入未确认.*uboot.*3317962e9872/);
  h.get('fl-event-raw').open = true;
  h.get('fl-copy-events').click();
  assert.match(copied, /任务 ID current-run\n\n1 · Fastboot getvar:version · OKAY/);
  assert.match(h.get('fl-event-status').textContent, /执行记录已复制/);
});

test('a NOR-specific phase preserves an uncertain final write receipt and diagnostic', async () => {
  const h=harness();
  h.api.open(board,{id:'uncertain-nor',kind:'flash',state:'failed',
    error:'NOT CONFIRMED （诊断 010101010101）: protocol-failed', progress:{phase:'writing-nor',partition:'uboot'},
    flash:{operation:'stream',write_result:'not-started'},result:{write_result:{status:'partial-or-unknown'}}});
  h.take('/api/flash-capabilities').resolve(capabilities);await drain();
  assert.match(h.get('fl-task-status').textContent,/NOR 分区写入未确认.*uboot.*010101010101/);
});

test('EC and NOR use timed steps without feeding firmware speed into the system-disk ETA', async () => {
  const mib=1024**2, diskSize=12*1024*mib, total=diskSize+3*mib+512;
  let now=1795662000000;
  const h=harness(null, {}, () => now);
  const firmware={component:'Firmware',storage:'NOR'}, disk={component:'OS',storage:'active'};
  const plan={ec:{state:'selected'},writes:[{...firmware,partition:'bootinfo',size:512},
    {...firmware,partition:'uboot',size:3*mib},{...disk,partition:'rootfs',size:diskSize}]};
  const media_written = {nor:{target:'nor:0', partition_table:'partition_nor.json',
    writes:[{partition:'uboot', extents:[{offset:4096, size:512}]}]}};
  const current={id:'mixed-write',kind:'flash',state:'running',flash:{write_result:'running',plan,media_written},
    progress:{phase:'writing',done:0,total,storage:'EC',partition:'EC',step_started_ms:now-5000}};
  h.api.open({...board,usb_link_speed:4}, current);
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-write-target').textContent,'EC');
  assert.match(h.get('fl-write-count').textContent,/已用 5 秒.*预计 20 秒/);
  assert.equal(h.get('fl-partition-progress').value,.25);
  assert.match(h.get('fl-progress-text').textContent,/预计剩余写入时间 3 分钟/);
  assert.match(h.get('fl-results').textContent,/进行中/);
  const writeScope = () => h.get('fl-results').children.flatMap(node => node.children || [])
    .find(node => node.tagName === 'details');
  const scope = writeScope();
  scope.open = true;
  assert.match(scope.textContent, /uboot · 0x1000 · 512 B/);
  async function report(progress) {
    const poll=[...h.timers.values()].at(-1); h.timers.clear(); poll(); await drain();
    h.take('/api/task?id=mixed-write').resolve({task:{...current,progress:{phase:'writing',total,...progress}}});
    await drain();h.take('/api/flash-events').resolve({events:[]});await drain();
  }
  now+=10000;
  const uboot={component:'Firmware',storage:'active',partition:'uboot',done:512,partition_total:3*mib,partition_done:0,
    bytes_per_second:128,step_started_ms:now-10000};
  await report(uboot);
  assert.equal(writeScope(), scope, 'the same task poll keeps the expanded write receipt');
  assert.equal(scope.open, true);
  assert.equal(h.get('fl-write-target').textContent,'NOR · uboot');
  assert.match(h.get('fl-write-count').textContent,/擦除并写入.*已用 10 秒/);
  assert.equal(h.get('fl-progress').value,512);
  assert.deepEqual(h.get('fl-firmware-steps').children.map(part=>part.dataset.state),['completed','completed','running']);
  assert.match(h.get('fl-progress-text').textContent,/预计剩余写入时间 2 分钟/);
  now+=60000;
  await report(uboot);
  assert.match(h.get('fl-write-count').textContent,/等待板卡确认/);
  assert.doesNotMatch(h.get('fl-progress-text').textContent,/预计剩余/);
  await report({...disk,partition:'rootfs',done:3*mib+512+100*mib,partition_total:diskSize,partition_done:100*mib,
    bytes_per_second:200*mib,step_started_ms:now-4000});
  assert.equal(h.get('fl-firmware-steps').hidden,true);
  assert.match(h.get('fl-progress-text').textContent,/预计剩余写入时间 1 分钟/);
  assert.match(h.get('fl-write-count').textContent,/平均写入速率/);
});

test('live Go partition names are submitted with their storage id when no synthetic id exists', async () => {
  const h = harness(); h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities, storages: [
    {id: 'nvme', label: 'NVMe disk', partitions: [{name: 'rootfs', size: 100}]}]}); await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.get('fl-mode').value = 'partitions'; h.get('fl-artifact').value = artifact.id;
  h.get('fl-artifact').emit('change');
  const row = partitionRows(h)[0]; assert.match(row.node.textContent, /NVMe disk \/ rootfs/);
  choosePartitionArtifact(row, artifact.id);
  h.get('fl-plan').click(); const preview = h.take('/api/flash-plan');
  assert.deepEqual(preview.payload.selections, [{storage: 'nvme', partition: 'rootfs', artifact_id: artifact.id}]);
});

test('raw disk target is explicitly selected and changing it invalidates the fixed plan', async () => {
  const h = harness(); await open(h);
  assert.equal(h.get('fl-target-storage').value, '', 'multiple storages never silently select the first one');
  h.get('fl-target-storage').value = 'disk-b'; h.get('fl-target-storage').emit('change');
  h.get('fl-plan').click(); const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.target_storage, 'disk-b');
  preview.resolve({plan: {id: 'raw-plan', writes: [{storage: 'disk-b', kind: 'disk', size: 32}], write_layout: true}}); await drain();
  assert.equal(h.get('fl-start').disabled, false);
  h.get('fl-target-storage').value = 'disk-a'; h.get('fl-target-storage').emit('change');
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-target-storage-field').hidden, true);
});

function recoveredAttempt(task, reason) {
  return {...task, flash:{...task.flash, recovery_required:false, recovery_confirmation:{
    attempt_id:task.flash.attempt_id, process_stopped_confirmed:true, actor:'web', reason,
  }}};
}

test('rare recovery release requires stopped evidence and preserves the original failed task result', async () => {
  const h = harness(); const failed = {id: 'recovery-task', kind: 'flash', state: 'failed',
    error: 'process cleanup unconfirmed', progress: {}, result: {write_result: 'partial-or-unknown'},
    flash: {attempt_id: 'attempt-1', recovery_required: true}};
  h.api.open(board, failed); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  assert.equal(h.get('fl-recovery-field').hidden, false); assert.equal(h.get('fl-release').disabled, true);
  h.get('fl-release').click(); assert.equal(h.requests.some(entry => entry.url === '/api/flash-recovery'), false);
  h.get('fl-recovery-reason').value = 'Checked external process list; no flasher remains';
  h.get('fl-recovery-reason').emit('input'); assert.equal(h.get('fl-release').disabled, false);
  h.get('fl-release').click(); const release = h.take('/api/flash-recovery');
  assert.deepEqual(release.payload, {key: 'board-1', serial: 'SN-1', actor: 'web', id: 'recovery-task',
    attempt_id: 'attempt-1', reason: 'Checked external process list; no flasher remains', confirm_stopped: true});
  release.reject(new Error('recovery response lost')); await drain();
  h.take('/api/task?id=recovery-task').resolve({task: recoveredAttempt(failed, release.payload.reason)}); await drain();
  assert.equal(h.get('fl-recovery-field').hidden, true);
  assert.match(h.get('fl-task-id').textContent, /失败.*任务 ID recovery-task/);
  assert.match(h.get('fl-results').textContent, /可能部分写入，结果待确认/);
  assert.match(h.get('fl-status').textContent, /不表示写入成功/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('reopening recovery with a new attempt discards the old evidence and receipt', async () => {
  const h = harness();
  const first = {id:'original-hold', kind:'flash', state:'failed', progress:{},
    flash:{attempt_id:'attempt-original', recovery_required:true}};
  const second = {...first, id:'second-hold', flash:{...first.flash, attempt_id:'attempt-second'}};
  h.api.open(board, first); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.get('fl-recovery-reason').value = 'Confirmed original process stopped';
  h.get('fl-recovery-reason').emit('input');
  h.get('fl-release').click();
  assert.equal(h.get('fl-release').disabled, true);
  h.get('fl-release').click();
  const pending = h.take('/api/flash-recovery');
  h.api.open(board, second); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  assert.equal(h.get('fl-recovery-reason').value, '');
  assert.equal(h.get('fl-release').disabled, true);
  pending.resolve({task:recoveredAttempt(first, pending.payload.reason)});
  await drain();
  assert.match(h.get('fl-task-id').textContent, /second-hold/);
  assert.equal(h.get('fl-recovery-field').hidden, false);
  assert.equal(h.requests.some(entry => ['/api/flash-recovery','/api/task-start'].includes(entry.url)), false);
});

test('a release receipt for the same task and another attempt keeps recovery pending', async () => {
  const h = harness();
  const failed = {id:'recover-attempt',kind:'flash',state:'failed',result:{write_result:'partial-or-unknown'},
    flash:{attempt_id:'reviewed-attempt',recovery_required:true}};
  h.api.open(board,failed); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.get('fl-recovery-reason').value = 'Reviewed the original process';
  h.get('fl-recovery-reason').emit('input');
  h.get('fl-release').click();
  const release = h.take('/api/flash-recovery');
  assert.equal(release.payload.attempt_id,failed.flash.attempt_id);
  release.resolve({task:{...failed,flash:{attempt_id:'other-attempt',recovery_required:false}}}); await drain();
  h.take('/api/task?id=recover-attempt').resolve({task:failed}); await drain();
  assert.equal(h.get('fl-recovery-field').hidden,false);
  assert.match(h.get('fl-status').textContent,/尚未确认释放/);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('failed inspection cleanup opens its retained recovery task without replaying inspection', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({ok: false, error: 'cleanup unconfirmed', recovery_required: true, task_id: 'inspect-hold'}, 503); await drain();
  h.take('/api/task?id=inspect-hold').resolve({task: {id: 'inspect-hold', kind: 'flash-inspect', state: 'failed', progress: {},
    flash: {attempt_id: 'inspection-attempt', recovery_required: true, write_result: 'not-started'}}}); await drain();
  assert.equal(h.get('fl-recovery-field').hidden, false);
  assert.match(h.get('fl-task-id').textContent, /inspect-hold/);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-plan'), false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('refresh restores a terminal inspection recovery hold as well as ordinary flash tasks', async () => {
  const h = harness(); h.api.open(board); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks: [{id: 'old-inspection', kind: 'flash-inspect', state: 'interrupted', progress: {},
    flash: {attempt_id: 'old-attempt', recovery_required: true}}]}); await drain();
  assert.equal(h.get('fl-recovery-field').hidden, false);
  assert.match(h.get('fl-task-id').textContent, /已中断.*任务 ID old-inspection/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('write preview includes the full sector write range and explicit zero padding', async () => {
  const h = harness(); await open(h); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan: {id: 'padded-plan', write_layout: false,
    writes: [{storage: 'disk-a', partition: 'boot', size: 513, write_size: 1024, sha256: artifact.sha256,
      write_sha256: 'c'.repeat(64)}]}}); await drain();
  assert.match(h.get('fl-preview').textContent, /1024 B/);
  assert.match(h.get('fl-preview').textContent, /载荷 513 字节，扇区尾部补零 511 字节/);
  assert.match(h.get('fl-preview').textContent, /写入范围 SHA-256/);
  assert.match(h.get('fl-preview').textContent, new RegExp('c'.repeat(64)));
  assert.match(h.get('fl-preview').textContent, new RegExp('载荷 SHA-256: ' + artifact.sha256));
  assert.equal(h.get('fl-start').disabled, false);
});

test('partition candidate artifact references are deduplicated across sector variants', async () => {
  const h = harness(); const current = {id: 'candidate-task', kind: 'flash', state: 'running',
    progress: {phase: 'awaiting-selection'}, flash: {inspection: {layout_digest: 'live', storages: capabilities.storages},
      payload_candidates: [{artifact_id: artifact.id, name: '512-byte sectors', size: 32},
        {artifact_id: artifact.id, name: '4096-byte sectors', size: 32}]}};
  h.api.open(board, current); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  const choices = partitionRows(h)[0].artifactSelect.children;
  assert.equal(choices.length, 2, 'one placeholder and one unique artifact');
  assert.equal(choices[1].value, artifact.id); assert.match(choices[1].textContent, /image.bin/);
});

test('automatic discovery probes one USB target and flashes without a UART or invented serial', async () => {
  const h = harness();
  h.api.discover();
  assert.equal(h.get('flash-dialog').open, true);
  const target = {target_id: 'usb-target-a', target_generation: 'generation-a', serial: '',
    label: 'SpacemiT loader', mode: 'bootrom', chip: 'k3', usb_link_speed: 3, usb: {port_path: [1, 4]}};
  h.take('/api/flash-discover').resolve({available: true, targets: [target]}); await drain();
  const history = h.take('/api/tasks');
  assert.match(history.url, /target_id=usb-target-a/);
  assert.doesNotMatch(history.url, /target_serial=|connection_id=|key=/);
  history.resolve({tasks: []}); await drain();
  const probe = h.take('/api/flash-target');
  assert.deepEqual(probe.payload, {actor: 'web', target_id: 'usb-target-a', target_generation: 'generation-a'});
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
  probe.resolve({target, capabilities}); await drain();
  assert.match(h.get('fl-usb-speed').textContent, /USB 2\.0/);
  assert.match(h.get('fl-board').textContent, /USB 端口 1\.4/);
  assert.equal(h.get('fl-usb-fast').hidden, true);
  assert.match(h.get('fl-usb-hint').textContent, /BootROM/);
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change'); h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.target_id, target.target_id);
  assert.equal(preview.payload.target_generation, target.target_generation);
  assert.equal('serial' in preview.payload, false);
  assert.equal('key' in preview.payload, false);
  preview.resolve({plan: {id: 'auto-plan', writes: [{storage: 'disk-a', partition: 'rootfs', size: 32}]}}); await drain();
  h.get('fl-start').click();
  const start = h.take('/api/task-start');
  assert.equal(start.payload.target_id, target.target_id);
  assert.equal(start.payload.target_generation, target.target_generation);
  assert.equal('connection_id' in start.payload, false);
  start.resolve({task:{id:'usb-speed-run', kind:'flash', state:'running',
    flash_targets:[{target_id:target.target_id, generation:target.target_generation}], progress:{phase:'writing'}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[{event:'usb-link', usb_link_speed:4}], next_after:1});
  await drain();
  assert.match(h.get('fl-usb-speed').textContent, /USB 3\.0.*5 Gb\/s/);
  assert.equal(h.get('fl-usb-fast').hidden, false);
  assert.equal(h.get('fl-usb-hint').textContent, '');
});

test('an invalidated automatic USB refresh cannot probe an old target after registry recovery', async () => {
  const h = harness();
  h.api.discover();
  h.take('/api/flash-discover').resolve({targets:[]});
  await drain();
  h.api.refreshUSB();
  const old = h.take('/api/flash-discover');
  h.api.invalidateUSB();
  h.api.refreshUSB();
  const fresh = h.take('/api/flash-discover');
  old.resolve({targets:[{target_id:'old', target_generation:'old-1'}]});
  await drain();
  assert.equal(h.requests.length, 0);
  fresh.resolve({targets:[{target_id:'fresh', target_generation:'fresh-1'}]});
  await drain();
  h.take('/api/tasks').resolve({tasks:[]});
  await drain();
  assert.equal(h.take('/api/flash-target').payload.target_generation, 'fresh-1');
});

test('USB picker shows the inspected serial on the selected connection without repeating the port', async () => {
  const h = harness();
  const item = {target_id:'selected', target_generation:'first', label:'USB 1.4', mode:'unknown', usb:{port_path:[1, 4]}};
  const pickerLabel = () => h.get('fl-device').children.find(opt => opt.value === item.target_id).textContent;
  h.api.discover();
  h.take('/api/flash-discover').resolve({targets:[item]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.match(pickerLabel(), /序列号待识别/);
  probe.resolve({target:{...item, mode:'bootrom', chip:'k3', label:'Bench A', serial:'test-k3-001'}, capabilities});
  await drain();
  assert.match(h.get('fl-board').textContent, /SN test-k3-001/);
  assert.match(pickerLabel(), /^USB 端口 1\.4 · K3 · SN test-k3-001/);
  assert.doesNotMatch(pickerLabel(), /待识别|USB 1\.4/);
  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[{...item, chip:'k3', mode:'bootrom', usb_link_speed:4}]}); await drain();
  assert.match(pickerLabel(), /SN test-k3-001.*5 Gb\/s/);
  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[{...item, target_generation:'second'}]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const next = h.take('/api/flash-target');
  assert.equal(next.payload.target_generation, 'second');
  assert.doesNotMatch(pickerLabel(), /test-k3-001|USB 1\.4/);
  assert.match(pickerLabel(), /序列号待识别/);
  next.resolve({target:{...item, target_generation:'second', label:'New board', serial:'test-k3-002'}, capabilities});
  await drain();
  assert.match(pickerLabel(), /SN test-k3-002/);
  assert.doesNotMatch(pickerLabel(), /test-k3-001/);
  assert.equal(h.requests.length, 0);
});
test('hotplug follows the selected USB connection without switching boards or disturbing choices', async () => {
  const h = harness(), one = {target_id:'one', target_generation:'one-1'}, two = {target_id:'two', target_generation:'two-1'};
  h.api.discover(); h.take('/api/flash-discover').resolve({targets:[]}); await drain();
  async function tick(targets) {
    h.api.refreshUSB(); h.api.refreshUSB();
    h.take('/api/flash-discover').resolve({targets}); await drain();
  }
  async function probe(expected) {
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const req = h.take('/api/flash-target');
    assert.equal(req.payload.target_generation, expected.target_generation);
    req.resolve({target:expected, capabilities}); await drain();
  }
  await tick([one]); await probe(one);
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-target-storage').value = 'disk-b';
  const picker = h.get('fl-device'), option = picker.children.find(node => node.value === 'one');
  await tick([one, two]); await tick([two, one]);
  await tick([two, {...one, usb_link_speed:5, usb:{port_path:[2, 4]}}]);
  assert.equal(h.get('fl-device'), picker);
  assert.equal(picker.children.find(node => node.value === 'one'), option);
  assert.match(option.textContent, /^USB 端口 2\.4.*10 Gb\/s/);
  assert.match(h.get('fl-board').textContent, /USB 端口 2\.4/);
  assert.match(h.get('fl-usb-speed').textContent, /10 Gb\/s/);
  assert.equal(h.get('fl-usb-fast').hidden, false);
  await tick([{...one, usb_link_speed:3, usb_location:'USB 2.4'}, two]);
  assert.match(h.get('fl-usb-speed').textContent, /480 Mb\/s/);
  assert.equal(h.get('fl-usb-fast').hidden, true);
  assert.equal(h.get('fl-artifact').value, artifact.id);
  assert.equal(h.get('fl-device').value, 'one');
  assert.equal(h.get('fl-target-storage').value, 'disk-b');
  assert.equal(h.requests.length, 0);
  await tick([two]);
  assert.equal(h.get('fl-device').value, '');
  assert.equal(h.requests.length, 0);
  const returned = {...one, target_generation:'one-2'};
  await tick([two, returned]); await probe(returned);
  assert.equal(h.get('fl-device').value, 'one');
  assert.equal(h.get('fl-artifact').value, artifact.id);
  h.api.refreshUSB(); const late = h.take('/api/flash-discover');
  h.get('fl-close').click(); late.resolve({targets:[]}); await drain();
  h.api.refreshUSB(); assert.equal(h.requests.length, 0);
  assert.equal(h.get('fl-device').value, 'one');
});

test('multiple USB candidates require an explicit target and pin its generation', async () => {
  const h = harness(); h.api.discover();
  const first = {target_id: 'usb-a', target_generation: 'first', label: 'One', usb: {port_path: [1, 2]}};
  const second = {target_id: 'usb-b', target_generation: 'second', label: 'Two', usb: {port_path: [1, 3]}};
  h.take('/api/flash-discover').resolve({targets: [first, second]}); await drain();
  assert.equal(h.requests.length, 0, 'do not open an arbitrary USB interface');
  assert.match(h.get('fl-status').textContent, /多个下载设备/);
  assert.match(h.get('fl-device').textContent, /USB 端口 1\.2.*USB 端口 1\.3/);
  assert.equal(h.get('fl-plan').disabled, true);
  h.get('fl-device').value = second.target_id; h.get('fl-device').emit('change');
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  const selected = h.take('/api/flash-target');
  assert.equal(selected.payload.target_id, second.target_id);
  assert.equal(selected.payload.target_generation, second.target_generation);
  selected.resolve({target: second, capabilities: {...capabilities, supported: false, reason: 'layout-unavailable'}}); await drain();
  assert.match(h.get('fl-status').textContent, /layout-unavailable/);
  assert.equal(h.get('fl-start').disabled, true);
});

test('USB capability replies must still belong to the selected attachment', async () => {
  const chosen = {target_id:'usb-chosen', target_generation:'original', serial:'SAME-SERIAL'};
  for (const reply of [
    {target:{...chosen,target_id:'another-port'}, capabilities},
    {target:{...chosen,target_generation:'reconnected'}, capabilities},
    {target:chosen, capabilities:{...capabilities,target_generation:'stale-capabilities'}},
    {...capabilities, target_id:'another-port'},
  ]) {
    const h = harness();
    h.api.open(chosen);
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const request = h.take('/api/flash-target');
    assert.equal(request.payload.target_id, chosen.target_id);
    assert.equal(request.payload.target_generation, chosen.target_generation);
    request.resolve(reply); await drain();
    assert.match(h.get('fl-status').textContent,/USB 刷机连接已变化/);
    h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
    h.get('fl-target-storage').value = 'disk-a';
    assert.equal(h.get('fl-plan').disabled, true);
    assert.equal(h.get('fl-start').disabled, true);
    h.get('fl-plan').click(); h.get('fl-start').click();
    assert.equal(h.requests.length,0);
  }
});

async function selectDuplicateSerialPort(h, features={}) {
  const targets=[4,5].map(n=>({eeprom_identity_supported:true,target_id:'usb-'+n,target_generation:'gen-'+n,serial:'DUPLICATE',usb:{port_path:[1,n]},...features}));
  h.api.discover();h.take('/api/flash-discover').resolve({targets});await drain();
  h.get('fl-device').value='usb-5';h.get('fl-device').emit('change');
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({error:'conflicting USB board identity'},409);await drain();
  return targets[1];
}

test('EEPROM editor remains available for duplicate serials and confirms the physical endpoint', async () => {
  let confirmation;
  const h=harness(null,{isOwner:()=>true,confirm:msg=>{confirmation=msg;return true;}});
  const selected=await selectDuplicateSerialPort(h);
  h.get('fl-identity-read').click();
  const read=h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');assert.equal(read.payload.target_id,'usb-5');
  const result={operation:'eeprom-read',target_id:'usb-5',serial:'DUPLICATE',mac:'00:01:02:03:04:05',target_generation:'loader-5',usb:selected.usb};
  read.resolve({task:{id:'read-1',state:'completed',result}});await drain();
  assert.equal(h.get('fl-identity-editor').hidden,false);
  assert.equal(h.get('fl-identity-save').disabled,true);
  assert.match(h.get('fl-identity-hint').textContent,/请输入/);
  h.get('fl-identity-field').value='serial';
  h.get('fl-identity-value').value='DUPLICATE';h.get('fl-identity-value').emit('input');
  assert.equal(h.get('fl-identity-save').disabled,true);
  assert.match(h.get('fl-identity-hint').textContent,/相同/);
  h.get('fl-identity-value').value='DUPLICATE2';h.get('fl-identity-value').emit('input');
  assert.equal(h.get('fl-identity-save').disabled,false);
  assert.equal(h.get('fl-identity-hint').hidden,true);
  h.get('fl-identity-field').value='mac';h.get('fl-identity-field').emit('change');
  h.get('fl-identity-value').value='02:01:02:03:04:05';h.get('fl-identity-value').emit('input');
  h.get('fl-identity-save').click();
  assert.match(confirmation,/1\.5[\s\S]*00:01:02:03:04:05 → 02:01:02:03:04:05/);
  const save=h.take('/api/flash-target');assert.equal(save.payload.read_id,'read-1');
  assert.equal(save.payload.target_generation,'loader-5');assert.equal(save.payload.serial,undefined);
  save.resolve({task:{id:'save-1',state:'completed',result:{...result,operation:'eeprom-save',mac:'02:01:02:03:04:05',verify_result:'verified',target_generation:'after-5'}}});await drain();
  assert.equal(h.get('fl-identity-save').disabled,true);
  assert.match(h.get('fl-identity-status').textContent,/已回读校验/);
});

test('a completed identity read from the other physical port never enables EEPROM writes', async () => {
  const h=harness(null,{isOwner:()=>true}), target=await selectDuplicateSerialPort(h);
  h.get('fl-identity-read').click();
  const request=h.take('/api/flash-target');
  request.resolve({task:{id:'crossed-read',state:'completed',result:{operation:'eeprom-read',
    target_id:target.target_id,target_generation:'other-generation',usb:{port_path:[1,4]},serial:'DUPLICATE',mac:'02:01:02:03:04:05'}}});
  await drain();
  assert.equal(h.get('fl-identity-save').disabled,true);
  assert.match(h.get('fl-identity-status').textContent,/重新检测 USB/);
  h.get('fl-identity-read').click();
  assert.equal(h.take('/api/flash-target').payload.target_generation,target.target_generation);
});

test('failed identity reads explain how to inspect the original task without replaying it', async () => {
  for (const [cause,recovery,hint] of [
    ['flashing executor reported failure',false,/读取板载身份失败.*诊断 abcdef123456.*刷机记录.*下载模式/],
    ['刷机 USB 接口正被占用。请检查其他刷机程序。',false,/USB 接口正被占用.*诊断 abcdef123456.*刷机记录/],
    ['flashing executor reported failure',true,/读取板载身份失败.*诊断 abcdef123456.*确认恢复/],
  ]) {
    const h=harness(null,{isOwner:()=>true});
    const target=await selectDuplicateSerialPort(h,{eeprom_identity_write_supported:false});
    h.get('fl-identity-read').click();
    const request=h.take('/api/flash-target');
    request.resolve({task:{id:'failed-read',kind:'flash-inspect',state:'failed',request_id:request.payload.request_id,
      error:cause+'（诊断 abcdef123456）',flash:{operation:'eeprom-read',target_id:target.target_id,
        target_generation:target.target_generation,cleanup_confirmed:!recovery,recovery_required:recovery}}});
    await drain();
    const text=h.get('fl-identity-status').textContent;
    assert.match(text,hint);
    if (recovery) assert.doesNotMatch(text,/下载模式|重新检测/);
    assert.doesNotMatch(text,/flashing executor|正在读取/);
    assert.equal(h.get('fl-identity-save').disabled,true);
    assert.equal(h.requests.filter(r=>r.url==='/api/flash-target').length,0);
  }
});

test('EEPROM identity uses only the priority in its own receipt and tolerates old readers', async () => {
  for (const [source, label] of [['eeprom:UFS','UFS'], ['eeprom:MMC','MMC'], ['eeprom:USB','USB'],
    ['eeprom-unset','未设置'], ['eeprom-unrecognized','无法识别'], ['ram-policy','未提供'], ['eeprom:other','未提供'], [undefined,'未提供']]) {
    const h = harness(null, {isOwner:()=>true});
    const target = await selectDuplicateSerialPort(h, {chip:'k3',eeprom_identity_write_supported:false});
    h.get('fl-identity-read').click();
    const read = h.take('/api/flash-target');
    read.resolve({task:{id:'identity',state:'completed',result:{operation:'eeprom-read', target_id:target.target_id,
      target_generation:'verified-loader',usb:target.usb,serial:'DUPLICATE',mac:'02:01:02:03:04:05',priority_source:source}}});
    await drain();
    const current = h.get('fl-identity-current').textContent;
    assert.match(current,/DUPLICATE.*02:01:02:03:04:05.*NOR 第二级启动介质/);
    assert.ok(current.endsWith(label), current);
    assert.equal(h.requests.some(r=>r.url === '/api/flash-selection' || r.payload?.action === 'eeprom-save'), false);
  }
});

test('EEPROM identity never guesses K3 boot settings for other targets', async () => {
  for (const chip of ['k1',undefined]) {
    const h = harness(null,{isOwner:()=>true});
    const target = await selectDuplicateSerialPort(h, {chip,eeprom_identity_write_supported:false});
    h.get('fl-identity-read').click();
    h.take('/api/flash-target').resolve({task:{id:'identity',state:'completed',result:{
      operation:'eeprom-read',target_id:target.target_id,target_generation:'verified-loader',usb:target.usb,
      serial:'DUPLICATE',mac:'02:01:02:03:04:05',priority_source:'eeprom:SSD'}}});
    await drain();
    assert.match(h.get('fl-identity-current').textContent,/DUPLICATE.*02:01:02:03:04:05/);
    assert.doesNotMatch(h.get('fl-identity-current').textContent,/NOR|SSD/);
  }
});

test('read-only EEPROM keeps the original USB request after a lost acknowledgement', async () => {
  const h=harness(null,{isOwner:()=>true}), target=await selectDuplicateSerialPort(h, {eeprom_identity_write_supported:false});
  h.get('fl-identity-read').click();
  const request=h.take('/api/flash-target');
  assert.equal(request.payload.serial,undefined);
  request.resolve({error:'registry outcome unknown'},503);await drain();
  assert.match(h.get('fl-identity-status').textContent,/原读取任务/);
  h.get('fl-identity-read').click();
  const original=h.take('/api/task?request_id=');
  assert.match(original.url,new RegExp('request_id='+request.payload.request_id+'&target_id='+target.target_id+'$'));
  original.resolve({task:{id:'retained-read',state:'completed',result:{operation:'eeprom-read',
    target_id:target.target_id,target_generation:'verified-loader',usb:target.usb,serial:'DUPLICATE',mac:'02:01:02:03:04:05'}}});
  await drain();
  assert.match(h.get('fl-identity-current').textContent,/DUPLICATE.*02:01:02:03:04:05/);
  assert.equal(h.get('fl-identity-save').hidden,true);
  assert.equal(h.get('fl-identity-save').disabled,true);
});

test('identity loading shows the current step and cancels only the displayed read, even when the cancellation reply is lost', async () => {
  const h = harness();
  const target = {target_id:'usb-unresolved', target_generation:'original-generation', serial:'',
    mode:'bootrom', chip:'k3', present:true, usb:{port_path:[1,5]}, eeprom_identity_supported:true,
    eeprom_identity_write_supported:false};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...target, supported:false,
    reason:'board-identity-read-required'}}); await drain();
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  assert.doesNotMatch(h.get('fl-identity-location').textContent + h.get('fl-status').textContent, /请点击/);
  assert.equal(h.get('fl-identity-read').textContent, '读取中…');
  const task = {id:'current-read',kind:'flash-inspect',state:'running',request_id:read.payload.request_id,
    progress:{phase:'preparing-loader',done:3,total:4},flash:{operation:'eeprom-read',
      target_id:target.target_id,target_generation:target.target_generation}};
  read.resolve({task}); await drain();
  const poll = h.take('/api/task?id=current-read');
  assert.match(poll.url, /target_id=usb-unresolved/);
  assert.match(h.get('fl-identity-status').textContent, /临时加载器.*3\s*\/\s*4/);
  assert.match(h.get('fl-status').textContent, /临时加载器/);
  h.get('fl-identity-cancel').click();
  h.get('fl-identity-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.payload.id,task.id);
  assert.equal(cancel.payload.target_id,target.target_id);
  cancel.reject(new Error('offline')); await drain();
  assert.match(h.get('fl-identity-status').textContent, /取消结果未确认/);
  poll.resolve({task:{...task,state:'cancelled'}}); await drain();
  assert.equal(h.get('fl-identity-read').disabled,false);
  assert.equal(h.get('fl-identity-read').textContent,'读取板载身份');
  assert.match(h.get('fl-identity-status').textContent,/已取消/);
  assert.doesNotMatch(h.get('fl-status').textContent,/临时加载器/);
  assert.equal(h.requests.length,0);
});

test('reopening an interrupted identity read checks its request before offering cancellation', async () => {
  const h = harness();
  const target = {target_id:'usb-example',target_generation:'first',serial:'',chip:'k1',present:true,usb:{port_path:[1,5]},
    eeprom_identity_supported:true,eeprom_identity_write_supported:true};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:{...target,supported:false,reason:'board-identity-read-required'}}); await drain();
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  read.reject(new Error('offline')); await drain();
  assert.equal(h.get('fl-identity-read').textContent,'查询原读取任务');
  assert.doesNotMatch(h.get('fl-identity-location').textContent + h.get('fl-status').textContent, /请点击/);
  h.get('fl-identity-read').click();
  const lookup = h.take('/api/task?request_id=' + read.payload.request_id);
  const task = {id:'original-read',state:'running',kind:'flash-inspect',request_id:read.payload.request_id,
    flash:{operation:'eeprom-read',target_id:target.target_id,target_generation:target.target_generation}};
  lookup.resolve({task});await drain();
  const poll = h.take('/api/task?id=original-read');
  h.get('fl-identity-cancel').click();
  const cancel = h.take('/api/task-cancel');
  poll.resolve({task:{...task,state:'failed',error:'准备临时加载器超时，未读取板载身份。'}});await drain();
  assert.match(h.get('fl-identity-status').textContent,/临时加载器超时/);
  const terminal = h.get('fl-status').textContent;
  cancel.reject(new Error('offline'));await drain();
  assert.equal(h.get('fl-status').textContent,terminal);
  assert.doesNotMatch(h.get('fl-identity-status').textContent,/取消结果未确认/);
  assert.equal(h.requests.length,0);
});

test('an incomplete read receipt stays queryable and does not claim to be still running', async () => {
  const h = harness(null,{isOwner:()=>true});
  const target = await selectDuplicateSerialPort(h,{eeprom_identity_write_supported:false});
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  read.resolve({task:{id:'incomplete',kind:'flash-inspect',state:'completed',request_id:read.payload.request_id}});
  await drain();
  assert.match(h.get('fl-identity-status').textContent,/任务响应与请求不匹配/);
  assert.doesNotMatch(h.get('fl-status').textContent,/正在读取/);
  h.get('fl-identity-read').click();
  const retry = h.take('/api/task?request_id=' + read.payload.request_id);
  retry.resolve({task:{id:'incomplete',state:'completed',result:{operation:'eeprom-read',
    target_id:target.target_id,target_generation:target.target_generation,usb:target.usb,
    serial:'DUPLICATE',mac:'02:01:02:03:04:05'}}});
  await drain();
  assert.match(h.get('fl-identity-current').textContent,/DUPLICATE/);
  assert.equal(h.requests.some(r => r.payload?.action === 'eeprom-read'),false);
});

test('identity cancellation needs an exact live request, operation and USB attachment', async () => {
  for (const change of [{request_id:undefined},{request_id:'other'},{kind:'flash'},
    {flash:{operation:'eeprom-save'}},{flash:{target_id:'neighbor'}},{flash:{target_generation:'next'}}]) {
    const h = harness(null,{isOwner:()=>true});
    const target = await selectDuplicateSerialPort(h,{eeprom_identity_write_supported:false});
    h.get('fl-identity-read').click();
    const read = h.take('/api/flash-target');
    const task = {id:'unmatched-read',state:'running',kind:'flash-inspect',request_id:read.payload.request_id,...change,
      flash:{operation:'eeprom-read',target_id:target.target_id,target_generation:target.target_generation,...change.flash}};
    read.resolve({task}); await drain();
    assert.ok(!h.get('fl-identity').children.some(node => node.id === 'fl-identity-cancel'));
    const poll = h.take('/api/task?id=unmatched-read');
    poll.resolve({task:{...task,state:'cancelled'}}); await drain();
    assert.equal(h.requests.some(r => r.url === '/api/task-cancel'),false);
  }
});

test('refresh and history keep a running board identity read distinct from a flash', async () => {
  const h = harness();
  const target = {target_id:'usb-read-only',target_generation:'same-connection',usb:{port_path:[5,3]},
    eeprom_identity_supported:true,chip:'k3',mode:'bootrom',present:true};
  const task = {id:'running-read',state:'running',kind:'flash-inspect',request_id:'read-origin',
    progress:{phase:'preparing-loader',done:3,total:4},flash:{operation:'eeprom-read',
      target_id:target.target_id,target_generation:target.target_generation,write_result:'not-started'}};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  assert.equal(h.get('fl-cancel').textContent,'取消读取');
  assert.equal(h.get('fl-cancel').disabled,false);
  assert.equal(h.get('fl-execution-title').textContent,'读取板载身份');
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[task]}); await drain();
  assert.match(h.get('fl-history-list').textContent,/读取板载身份.*执行中.*running-read/);
  assert.equal(h.requests.some(r => r.url === '/api/flash-target'),false);
});

test('a shared browser can identify an unresolved USB target but cannot edit EEPROM', async () => {
  let copied;
  const h = harness(null, {copyText(value) { copied = JSON.parse(value); return true; }});
  const target = {target_id:'usb-unresolved', target_generation:'original-generation', serial:'',
    mode:'loader', chip:'k3', present:true, usb:{port_path:[1,5]}, eeprom_identity_supported:true,
    eeprom_identity_write_supported:true};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...target, supported:false,
    reason:'board-identity-read-required'}}); await drain();
  assert.equal(h.get('fl-identity').open,true);
  assert.equal(h.get('fl-identity').dataset.required,'true');
  assert.match(h.get('fl-identity-location').textContent,/读取板载身份.*继续/);
  assert.equal(h.get('fl-identity-read').disabled,false);
  h.get('fl-identity-read').click();
  const denied = h.take('/api/flash-target');
  denied.resolve({error:'此刷机操作需要主访问身份'},403); await drain();
  assert.equal(h.get('fl-identity-status').textContent,'此刷机操作需要主访问身份');
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');
  const resolved = {...target, target_generation:'verified-loader', serial:'BOARD-SAMPLE-01'};
  read.resolve({task:{id:'resolved-read',state:'completed',result:{operation:'eeprom-read',
    target_id:target.target_id,target_generation:resolved.target_generation,usb:target.usb,
    serial:resolved.serial,mac:'02:01:02:03:04:05'}}}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation,resolved.target_generation);
  probe.resolve({target:resolved, capabilities:{...usbCapabilities, ...resolved}}); await drain();
  assert.equal(h.get('fl-identity').dataset.required,'false');
  assert.match(h.get('fl-identity-current').textContent,/BOARD-SAMPLE-01/);
  h.get('fl-identity-copy-target').click();
  assert.deepEqual(copied, {target_id:resolved.target_id, target_generation:resolved.target_generation, serial:resolved.serial});
  assert.equal(h.get('fl-identity-save').hidden,true);
  assert.equal(h.get('fl-identity-save').disabled,true);
  assert.equal(h.requests.some(request => request.payload?.action === 'eeprom-save'),false);
});

test('ordinary K3 flash follows only a verified BootROM to SuperSpeed handoff', async () => {
  for (const state of ['ok','lost','wrong-port','stale','probe-port','probe-serial']) {
    const h = harness(null, {isOwner:() => true});
    const target = {target_id:'usb-rom', target_generation:'rom-gen', serial:'', mode:'bootrom', chip:'k3',
      present:true, usb:{port_path:[1,5]}, eeprom_identity_supported:true, eeprom_identity_write_supported:true};
    h.api.open(target);
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target, capabilities:{...target, supported:false,
      reason:'board-identity-read-required'}}); await drain();
    h.get('fl-identity-read').click();
    let read = h.take('/api/flash-target');
    if (state === 'lost') {
      const original = read.payload.request_id;
      read.resolve({error:'lost response'},503); await drain();
      h.get('fl-identity-read').click();
      read = h.take('/api/task?request_id=');
      assert.ok(read.url.includes(original));
    }
    const loader = {...target,mode:'loader',serial:'BOARD-TEST',target_generation:'loader-gen',usb_link_speed:4,usb:{port_path:[2,6]}};
    read.resolve({task:{id:'read',state:'completed',result:{operation:'eeprom-read',...loader,mac:'02:01:02:03:04:05',priority_source:'eeprom:SSD',
      previous_usb_endpoint:state === 'wrong-port' ? '1.4' : '1.5',
      previous_target_generation:state === 'stale' ? 'other' : 'rom-gen'}}}); await drain();
    if (state === 'wrong-port' || state === 'stale') {
      assert.equal(h.requests.some(r => r.url === '/api/flash-target'),false);
      assert.equal(h.get('fl-identity-save').disabled,true);
      continue;
    }
    const probe = h.take('/api/flash-target');
    assert.equal(probe.payload.target_generation,'loader-gen');
    const checked = state === 'probe-port' ? {...loader,usb:{port_path:[2,7]}}
      : state === 'probe-serial' ? {...loader,serial:'OTHER-BOARD'} : loader;
    probe.resolve({target:checked,capabilities:{...usbCapabilities,...checked}}); await drain();
    if (state.startsWith('probe-')) {
      assert.equal(h.get('fl-identity-save').disabled,true);
      assert.match(h.get('fl-identity-status').textContent,/重新检测下载设备/);
      continue;
    }
    assert.match(h.get('fl-usb-speed').textContent,/USB 3\.0/);
    assert.match(h.get('fl-identity-location').textContent,/2\.6/);
    assert.match(h.get('fl-identity-current').textContent,/BOARD-TEST.*02:01:02:03:04:05.*NOR 第二级启动介质.*SSD/);
    assert.match(h.get('fl-identity').textContent, /板载身份与 NOR 启动介质/);
    assert.equal(h.get('fl-identity').dataset.required,'false');
  }
});

test('an uncertain EEPROM save looks up the original receipt without submitting another write', async () => {
  let confirmations=0;
  const h=harness(null,{isOwner:()=>true,confirm:()=>{confirmations++;return true;}});
  const target=await selectDuplicateSerialPort(h, {eeprom_identity_write_supported:true});
  await boundInventory(h, {devices:[]}, {serial_bindings:[]});
  h.get('fl-identity-read').click();
  const result={operation:'eeprom-read',target_id:target.target_id,target_generation:target.target_generation,
    usb:target.usb,serial:'DUPLICATE',mac:'02:01:02:03:04:05'};
  h.take('/api/flash-target').resolve({task:{id:'read-before-write',state:'completed',result}});await drain();
  h.get('fl-identity-value').value='BOARD-NEW';h.get('fl-identity-value').emit('input');
  h.get('fl-identity-save').click();
  const write=h.take('/api/flash-target');
  assert.equal(write.payload.read_id,'read-before-write');
  write.resolve({error:'request timeout'},408);await drain();
  assert.equal(h.get('fl-identity-read').textContent,'查询原修改任务');
  h.get('fl-identity-read').click();
  const original=h.take('/api/task?request_id=');
  assert.match(original.url,new RegExp('request_id='+write.payload.request_id+'&target_id='+target.target_id+'$'));
  assert.equal(confirmations,1);
  original.resolve({task:{id:'original-write',state:'completed',result:{...result,operation:'eeprom-save',
    target_generation:'after-write',serial:'BOARD-NEW',verify_result:'verified'}}});await drain();
  assert.match(h.get('fl-identity-status').textContent,/已回读校验/);
  assert.equal(h.get('fl-identity-save').disabled,true);
  for (const url of ['/api/devices','/api/control-slots','/api/capabilities']) {
    assert.equal(h.paths.filter(path => path === url).length, 1, url);
  }
  assert.equal(h.requests.length,0);
});

test('a serial board without a fixed binding probes only its console-paired USB port', async () => {
  const h = harness();
  h.api.open(board);
  h.take('/api/flash-capabilities?key=').resolve({supported:false,reason:'flashing is not configured for this board',board_serial:'SN-1'});await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  const other = {target_id: 'usb-a', target_generation: 'first', label: 'k3 · 1.2', usb: {port_path: [1, 2]},
    console_link: {state: 'linked', serial: 'OTHER-SN'}};
  const mine = {target_id: 'usb-b', target_generation: 'second', label: 'Pico', usb: {port_path: [1, 3]},
    console_link: {state: 'linked', serial: 'SN-1', serial_label: 'Pico'}};
  h.take('/api/flash-discover').resolve({targets: [other, mine]}); await drain();
  assert.match(h.get('fl-device').textContent, /SN SN-1 · 串口已配对/);
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_id, 'usb-b');assert.equal(probe.payload.target_generation, 'second');
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'), false);
});

test('a console pairing that names another board asks for an explicit board swap', async () => {
  const h = harness(); h.api.discover();
  const target = {target_id: 'usb-c', target_generation: 'third', label: 'old', usb: {port_path: [1, 4]}};
  h.take('/api/flash-discover').resolve({targets: [target]}); await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target: {...target, serial: 'NEW-SN', console_link: {state: 'mismatch',
    serial: 'OLD-SN', serial_label: 'old', usb_serial: 'NEW-SN'}}, capabilities}); await drain();
  assert.match(h.get('fl-status').textContent, /old · SN OLD-SN.*SN NEW-SN.*「换板」.*重新检测 USB/);
});

test('a failed USB pairing stays visible after EEPROM read and image selection until a fresh probe', async () => {
  for (const [error, message] of [
    ["USB board serial does not match the paired console's board serial", /板号与串口记录不一致.*「换板」/],
    ['USB pairing echo was received on multiple serial ports', /多个串口.*检查目标板/],
    ['USB probe could not confirm the selected board console link', /未能确认 USB.*「换板」/]
  ]) {
    const h = harness(null, {isOwner:()=>true});
    const target = {target_id:'usb-c', target_generation:'first', mode:'loader', usb:{port_path:[1,4]}, eeprom_identity_supported:true};
    h.api.discover();
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({error},409); await drain();
    const blocked = () => {
      assert.match(h.get('fl-pairing-hint').textContent, message);
      assert.equal(h.get('fl-plan').disabled,true);
      assert.equal(h.get('fl-start').disabled,true);
    };
    blocked();
    h.get('fl-identity-read').click();
    const result = {...target, operation:'eeprom-read', serial:'NEW-SN', mac:'02:01:02:03:04:05'};
    h.take('/api/flash-target').resolve({task:{id:'read-1', state:'completed', result}}); await drain();
    assert.match(h.get('fl-identity').textContent, /NEW-SN/);
    blocked();
    h.get('fl-files').files = [{name:'os.tar.gz', size:1, slice:() => ({arrayBuffer:async () => new Uint8Array([1]).buffer})}];
    h.get('fl-files').emit('change');
    const image = {...artifact, name:'os.tar.gz', size:1};
    h.take('/api/image-workspace').resolve({artifact:image}); await drain();
    h.take('/api/artifact-append').resolve({artifact:{received:1}}); await drain();
    h.take('/api/artifact-seal').resolve({artifact:image, preparation_task:{id:'prepare',state:'completed'}}); await drain();
    blocked();
    h.get('fl-plan').click();
    assert.equal(h.requests.some(r => r.url === '/api/flash-plan' || r.url === '/api/task-start'),false);
    h.get('fl-discover').click();
    const next = {...target, target_generation:'second', serial:'NEW-SN'};
    h.take('/api/flash-discover').resolve({targets:[next]}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target:next, capabilities}); await drain();
    assert.equal(h.get('fl-pairing-hint').textContent,'');
    assert.equal(h.get('fl-artifact').value, image.id);
    assert.equal(h.get('fl-plan').disabled,false);
    assert.equal(h.get('fl-start').disabled,true);
  }
});

test('late USB discovery does not replace another board and absent devices keep an actionable explanation', async () => {
  const h = harness(); h.api.discover(); const old = h.take('/api/flash-discover');
  h.api.open(board); h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  old.resolve({targets: [{target_id: 'stale', target_generation: 'old'}]}); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'), false);
  assert.match(h.get('fl-board').textContent, /Pico/);
  const empty = harness(); empty.api.discover();
  empty.take('/api/flash-discover').resolve({available: true, targets: []}); await drain();
  assert.match(empty.get('fl-status').textContent, /USB 数据线和下载模式/);
  assert.equal(empty.get('fl-files').disabled, false);
});

test('USB-only setup can rescan after a missing component, failed probe or lost preview target', async () => {
  const h = harness(), target = {target_id:'usb-a', target_generation:'first'};
  h.api.discover();
  h.take('/api/flash-discover').resolve({available:false, targets:[], reason:'bundled flashing executor is unavailable'}); await drain();
  assert.match(h.get('fl-status').textContent, /刷机组件不可用/);
  assert.equal(h.get('fl-status').dataset.error, 'true');
  for (const generation of ['first', 'second', 'third']) {
    assert.equal(h.get('fl-discover').hidden, false);
    assert.equal(h.get('fl-discover').disabled, false);
    assert.equal(h.get('fl-start').disabled, true);
    h.get('fl-discover').click();
    const current = {...target, target_generation:generation};
    h.take('/api/flash-discover').resolve({available:true, targets:[current]}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const probe = h.take('/api/flash-target');
    assert.equal(probe.payload.target_generation, generation);
    if (generation === 'first') {
      probe.resolve({error:'USB connection changed during capability detection'}, 409); await drain();
      assert.match(h.get('fl-status').textContent, /连接已变化.*重新检测 USB/);
    } else {
      probe.resolve({target:current, capabilities}); await drain();
      if (generation === 'second') {
        h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
        h.get('fl-plan').click();
        h.take('/api/flash-plan').resolve({error:'selected USB flash target is missing or ambiguous'}, 409); await drain();
        assert.match(h.get('fl-status').textContent, /重新检测 USB.*端口/);
      }
    }
  }
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.some(r => r.url === '/api/flash-plan' || r.url === '/api/task-start'), false);
});

test('select and stage an image on the controller before detecting a board', async () => {
  const h = harness(); await h.api.open();
  assert.equal(h.requests.length, 0);
  for (const id of ['fl-local', 'fl-cache', 'fl-store', 'fl-url-toggle']) assert.equal(h.get(id).disabled, false);
  h.get('fl-files').files = [{name: 'os.tar.gz', size: 1, slice: () => ({arrayBuffer: async () => new Uint8Array([1]).buffer})}];
  h.get('fl-files').emit('change');
  const stage = h.take('/api/image-workspace');
  assert.deepEqual(stage.payload, {action: 'stage', name: 'os.tar.gz', size: 1});
  const image = {...artifact, name: 'os.tar.gz', size: 1};
  stage.resolve({artifact: image}); await drain();
  h.take('/api/artifact-append').resolve({artifact: {received: 1}}); await drain();
  h.take('/api/artifact-seal').resolve({artifact: image, preparation_task: {id:'prepare', state:'completed'}}); await drain();
  assert.equal(h.get('fl-artifact').value, image.id);
  assert.equal(h.get('fl-plan').disabled, true);
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-discover').click(); h.take('/api/flash-discover').resolve({targets: []}); await drain();
  assert.match(h.get('fl-source-summary').textContent, /os.tar.gz/);
  assert.equal(h.requests.length, 0);
  h.get('fl-discover').click();
  const target = {target_id:'attached', target_generation:'now'};
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...capabilities, artifacts:[image]}}); await drain();
  assert.equal(h.get('fl-artifact').value, image.id);
  assert.equal(h.get('fl-plan').disabled, false);
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.length, 0);
});

test('a retained USB task can be observed without probing or reselecting a disconnected device', async () => {
  const h = harness();
  const target = {target_id: 'usb-task-target', target_generation: 'original', label: 'Disconnected target'};
  const current = {id: 'retained-usb-task', kind: 'flash', state: 'running', progress: {phase: 'writing'}};
  h.api.open(target, current); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target' || entry.url === '/api/flash-discover'), false);
  assert.match(h.take('/api/flash-events').url, /target_id=usb-task-target/);
  assert.match(h.get('fl-task-id').textContent, /retained-usb-task/);
  assert.equal(h.get('fl-discover').disabled, true, 'cannot switch target under an active operation');
});

test('clearing or refreshing a USB target invalidates a previously reviewed write plan', async () => {
  const h = harness();
  const target = {target_id: 'usb-planned', target_generation: 'old', label: 'USB target'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change'); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan: {id: 'old-plan', writes: [{storage: 'disk-a', size: 32}]}}); await drain();
  assert.equal(h.get('fl-start').disabled, false);
  h.get('fl-device').value = ''; h.get('fl-device').emit('change');
  assert.equal(h.get('fl-start').disabled, true);
  h.get('fl-start').click(); assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
  h.get('fl-discover').click(); h.take('/api/flash-discover').resolve({targets: []}); await drain();
  assert.equal(h.get('fl-plan').disabled, true);
  assert.equal(h.get('fl-start').disabled, true);
});

test('automatic primary-GPT capacity and missing readback remain explicit capabilities', async () => {
  const h = harness();
  const required = h.get('fl-verify').children.find(option => option.value === 'required');
  const target = {target_id: 'gpt-target', target_generation: 'one'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities: {...capabilities, storages: [{id: 'active', size: 4096,
    capacity_source: 'gpt-header', capacity_verified: false, verify: false, partitions: [{name:'ESP', offset:512, size:1024}]}]}}); await drain();
  assert.equal(h.get('fl-storage-details').hidden, false);
  assert.match(h.get('fl-live-gpt').textContent, /ESP/);
  assert.match(h.get('fl-verify').title, /不支持写后回读校验/);
  assert.match(h.get('fl-target-storage').textContent, /GPT 声明，容量待核验/);
  assert.equal(required.disabled, true);
  assert.equal(h.get('fl-verify').value, 'none');
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change'); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({plan:{id:'live-gpt-projection',write_layout:true,
    writes:[{component:'OS',storage:'active',target:'gpt',kind:'layout'},
      {component:'OS',storage:'active',partition:'rootfs',offset:1024,capacity:-1,size:1024}]}});
  await drain();
  assert.match(h.get('fl-preview').textContent,/原有分区.*ESP.*新分区.*rootfs/);
  assert.doesNotMatch(h.get('fl-preview').textContent,/原布局未读取/);
});

const nativeBootromTarget = {target_id:'native-bootrom', target_generation:'bootrom-generation', serial:'SN-1', mode:'bootrom', present:true};
const nativeLoader = {...nativeBootromTarget, target_generation:'prepared-generation', mode:'loader', usb:{port_path:[2,3,1]}};
const nativeBootromCaps = {...capabilities, ...nativeBootromTarget, bootrom_preview_supported:true,
  preparable:true, can_prepare_from_image:true, storage_inventory_only:true, modes:['full'], storages:[]};
const nativeLoaderCaps = {...capabilities, ...nativeLoader, board_serial:nativeLoader.serial};
function bootromPreview(request, state = 'running') {
  return {id:'native-bootrom-preview', kind:'flash-preview', request_id:request, state, updated:Date.now()/1000,
    flash_targets:[{target_id:nativeBootromTarget.target_id, generation:nativeBootromTarget.target_generation}],
    flash:{bootrom_preview:true, target_id:nativeBootromTarget.target_id, target_generation:nativeBootromTarget.target_generation,
      request_serial:nativeBootromTarget.serial, preview_intent:{artifact_id:artifact.id, mode:'full', verify:'none'}, preview_source:artifact}};
}
function completedBootromPreview(current) {
  return {...current, state:'completed', flash:{...current.flash, prepared_target_generation:nativeLoader.target_generation},
    result:{plan:{id:'bootrom-reviewed', mode:'full', ready:true, binding_revision:nativeLoaderCaps.binding_revision,
      target_id:nativeLoader.target_id, target_generation:nativeLoader.target_generation,
      writes:[{storage:'disk-a', partition:'rootfs', size:32}]}}};
}
async function submitBootromPreview(h) {
  h.api.open(nativeBootromTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:nativeBootromTarget, capabilities:nativeBootromCaps}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  assert.equal(h.get('fl-plan').disabled,false);
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.target_generation,nativeBootromTarget.target_generation);
  assert.equal(preview.payload.mode,'full');
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false,'no separate board preparation task');
  return preview;
}

test('native BootROM preview verifies its loader before offering a separate confirmed write', async () => {
  const h = harness(), preview = await submitBootromPreview(h), current = bootromPreview(preview.payload.request_id);
  preview.resolve({task:current},202); await drain();
  const poll = h.take('/api/task?id=');
  assert.equal(new URL(poll.url,'http://test').searchParams.get('target_id'),nativeBootromTarget.target_id);
  poll.resolve({task:completedBootromPreview(current)}); await drain();
  assert.equal(h.get('fl-start').disabled,true);
  const capabilities = h.take('/api/flash-capabilities?');
  assert.equal(new URL(capabilities.url,'http://test').searchParams.get('target_generation'),nativeLoader.target_generation);
  capabilities.resolve(nativeLoaderCaps); await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'review');
  assert.equal(h.get('fl-start').disabled,false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-selection'),false);
  h.get('fl-start').click();
  const write = h.take('/api/task-start');
  assert.equal(write.payload.target_id,nativeLoader.target_id);
  assert.equal(write.payload.target_generation,nativeLoader.target_generation);
  assert.equal(write.payload.serial,nativeLoader.serial);
  assert.equal(write.payload.plan_id,'bootrom-reviewed');
  assert.equal(write.payload.prepare_for_review,undefined);
  assert.notEqual(write.payload.request_id,preview.payload.request_id);
});

test('native BootROM preview is reachable from the registered board page using the matching USB target', async () => {
  const h = harness();
  h.api.open(board);
  h.take('/api/flash-capabilities?key=').resolve({board_serial:board.serial,supported:false,modes:[],storages:[],artifacts:[]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[nativeBootromTarget]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:nativeBootromTarget,capabilities:nativeBootromCaps}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-plan').click();
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.target_id,nativeBootromTarget.target_id);
  assert.equal(preview.payload.serial,board.serial);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
});

test('refresh follows the same native BootROM preview through handoff without probing the old USB generation', async () => {
  const storage = new Map(), h = harness(storage), preview = await submitBootromPreview(h);
  const current = bootromPreview(preview.payload.request_id);
  preview.resolve({ok:false, error:'receipt unknown', task_id:current.id, request_id:current.request_id},503); await drain();
  assert.match(h.get('fl-status').textContent,/查询原任务/);
  const refreshed = harness(storage);
  refreshed.api.open(nativeLoader);
  const lookup = refreshed.take('/api/task?request_id=');
  assert.match(lookup.url,new RegExp(current.request_id));
  lookup.resolve({task:{...current, flash:{...current.flash, prepared_target_generation:nativeLoader.target_generation}}}); await drain();
  assert.equal(refreshed.requests.some(entry => entry.url.startsWith('/api/flash-capabilities')),false);
  refreshed.take('/api/task?id=').resolve({task:completedBootromPreview(current)}); await drain();
  refreshed.take('/api/flash-capabilities?').resolve(nativeLoaderCaps); await drain();
  assert.equal(refreshed.get('fl-start').disabled,false);
  assert.equal(refreshed.requests.some(entry => ['/api/flash-target','/api/flash-plan','/api/task-start'].includes(entry.url)),false);
});

test('a wrong handoff generation, malformed receipt or changed board keeps native BootROM Confirm disabled', async () => {
  for (const changed of ['receipt', 'manifest', 'connection']) {
    const h = harness(), preview = await submitBootromPreview(h), current = bootromPreview(preview.payload.request_id);
    const completed = completedBootromPreview(current);
    if (changed === 'receipt') completed.flash.prepared_target_generation = 'different-generation';
    if (changed === 'manifest') completed.flash_targets = {target_id:nativeBootromTarget.target_id};
    preview.resolve({task:completed},202); await drain();
    if (changed === 'connection') {
      h.take('/api/flash-capabilities?').resolve({...nativeLoaderCaps, board_serial:'another-board'}); await drain();
    } else {
      assert.equal(h.requests.some(entry => entry.url.startsWith('/api/flash-capabilities?')),false);
    }
    assert.equal(h.get('fl-start').disabled,true);
    h.get('fl-start').click();
    assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
    assert.match(h.get('fl-status').textContent,/USB 刷机连接已变化/);
  }
});

test('a late native loader verification cannot present a write plan on a different board', async () => {
  const h = harness(), preview = await submitBootromPreview(h), current = bootromPreview(preview.payload.request_id);
  preview.resolve({task:completedBootromPreview(current)},202); await drain();
  const oldLoader = h.take('/api/flash-capabilities?');
  const other = {...nativeBootromTarget, target_id:'other-target', target_generation:'other-generation',serial:'SN-2'};
  h.api.open(other);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:other,capabilities:{...capabilities,...other}}); await drain();
  oldLoader.resolve(nativeLoaderCaps); await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'setup');
  assert.equal(h.get('fl-start').disabled,true);
  h.get('fl-start').click();
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
});

test('native BootROM preview preserves the original recovery receipt when the loader cannot be confirmed stopped', async () => {
  const h = harness(), preview = await submitBootromPreview(h), current = bootromPreview(preview.payload.request_id);
  preview.resolve({task:{...current, state:'interrupted', error:'loader stopped status unknown',
    flash:{...current.flash, attempt_id:current.id, recovery_required:true}}},202); await drain();
  assert.equal(h.get('fl-start').disabled,true);
  assert.equal(h.get('fl-recovery-field').hidden,false);
  h.get('fl-recovery-reason').value = '原加载器进程已停止'; h.get('fl-recovery-reason').emit('input');
  h.get('fl-release').click();
  const recovery = h.take('/api/flash-recovery');
  assert.equal(recovery.payload.id,current.id);
  assert.equal(recovery.payload.target_generation,nativeBootromTarget.target_generation);
});

for (const supported of [true, false]) test('BootROM image preparation is explicit, storage-free and continues partition selection in one task (supported=' + supported + ')', async () => {
  const h = harness(), target = {target_id: 'brom-target', target_generation: 'brom-one', mode: 'bootrom'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities: {...capabilities, supported,
    can_prepare_from_image: true, can_upload: true, modes: ['partitions'], storages: [], readback_supported: false}}); await drain();
  assert.equal(h.get('fl-mode').value, 'partitions');
  assert.equal(h.get('fl-mode').disabled, true);
  assert.equal(h.get('fl-files').disabled, false);
  assert.match(h.get('fl-status').textContent, /BootROM.*不写存储/);
  assert.match(h.get('fl-verify').title, /回读支持待确认/);
  assert.match(h.get('fl-partition-setup-note').textContent, /选择待刷镜像.*预览刷机准备步骤/);
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  assert.equal(h.get('fl-plan').disabled, false);
  assert.match(h.get('fl-plan').textContent, /准备步骤/);
  h.get('fl-plan').click(); const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.mode, 'partitions'); assert.deepEqual(preview.payload.selections, []);
  assert.equal(preview.payload.target_generation, target.target_generation);
  preview.resolve({requires_prepare: true, plan: {id: 'brom-prep', ready: false, write_layout: false, writes: []}}); await drain();
  assert.equal(h.get('fl-start').disabled, false);
  assert.match(h.get('fl-start').textContent, /准备刷机环境并读取布局/);
  assert.match(h.get('fl-preview').textContent, /不写入存储/);
  h.get('fl-start').click(); const submit = h.take('/api/task-start');
  const current = {id: 'same-brom-task', kind: 'flash', state: 'running', progress: {phase: 'awaiting-selection'},
    flash: {inspection: {layout_digest: 'actual-layout', storages: capabilities.storages}, payload_candidates: [artifact]}};
  submit.resolve({task: current}); await drain();
  assert.match(h.get('fl-task-id').textContent, /same-brom-task/);
  const row = partitionRows(h)[0]; choosePartitionArtifact(row, artifact.id);
  h.get('fl-select').click(); const selected = h.take('/api/flash-selection');
  assert.equal(selected.payload.id, current.id); assert.equal(selected.payload.preview, true);
  assert.equal(selected.payload.layout_digest, 'actual-layout');
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false, 'never create another preparation task');
});

test('BootROM full preview prepares the board and exposes its checked plan for one write confirmation', async () => {
  const h = harness(), target = {target_id: 'nor-target', target_generation: 'nor-brom'};
  h.api.open(target); h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities: {...capabilities, preparable: true,
    modes: ['partitions', 'full'], storages: []}}); await drain();
  assert.equal(h.get('fl-mode').disabled, false);
  assert.equal(h.get('fl-mode').value, 'full', 'full package is available without opening advanced settings');
  h.get('fl-mode').value = 'full'; h.get('fl-mode').emit('change');
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change');
  h.get('fl-plan').click(); const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.mode, 'full');
  const writes = [{storage: 'active', partition: 'layout', kind: 'layout', target: 'mtd', size: 123},
    {storage: 'active', partition: 'fsbl', kind: 'partition', size: 456}];
  preview.resolve({requires_prepare: true, plan: {id: 'nor-prep', ready: false,
    confirm_after_prepare: true, write_layout: true, writes}}); await drain();
  const submit = h.take('/api/task-start');
  assert.equal(submit.payload.prepare_for_review,true);
  submit.resolve({task:{id:'one-nor-task',kind:'flash',state:'queued',progress:{}}});await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'setup');
  assert.equal(h.get('fl-preview-overall').hidden,false);
  const poll = Array.from(h.timers.values())[0];
  poll();
  const finalPlan = {id: 'nor-checked', ready: true, confirm_after_prepare: true, write_layout: true,
    writes, erase_ranges: [{storage: 'active', offset: 0, size: 8388608}]};
  const current = {id: 'one-nor-task', kind: 'flash', state: 'running', progress: {phase: 'awaiting-selection'},
    flash: {confirmation_mode: 'full', prepared_plan: finalPlan,
      inspection: {layout_digest: 'mtd-capacity', storages: []}}};
  h.take('/api/task?id=one-nor-task').resolve({task:current});await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'review');
  assert.match(h.get('fl-preview').textContent, /擦除风险范围.*8388608/);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-selection'),false);
  assert.match(h.get('fl-select').textContent, /确认固件范围并刷写/);
  assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
  h.get('fl-select').click(); const commit = h.take('/api/flash-selection');
  assert.equal(commit.payload.id, current.id); assert.equal(commit.payload.plan_id, 'nor-checked');
  assert.ok(commit.payload.request_id); assert.equal(commit.payload.preview, undefined);
});

test('a recovered prepared plan only reaches review when it is ready and matches the original attachment and layout', async () => {
  const target = {target_id:'recover-bootrom',target_generation:'recover-attachment'};
  const valid = {id:'prepared-previous',ready:true,layout_digest:'live-layout',target_id:target.target_id,
    target_generation:target.target_generation,writes:[{storage:'active',partition:'fsbl',size:456}],
    erase_ranges:[{storage:'active',offset:0,size:8388608}]};
  for (const mismatch of [{ready:false}, {requires_prepare:true}, {target_generation:'unrelated-attachment'},
    {layout_digest:'old-layout'}, {target_id:'different-target'}, {writes:[]}]) {
    const h = harness();
    const task = {id:'recovered-prepared-task',kind:'flash',state:'running',progress:{phase:'awaiting-selection'},
      flash:{confirmation_mode:'full',write_result:'not-started',prepared_plan:{...valid,...mismatch},
        inspection:{layout_digest:'live-layout',storages:[]}}};
    h.api.open(target,task); await drain();
    assert.equal(h.get('flash-dialog').dataset.stage,'setup');
    assert.doesNotMatch(h.get('fl-preview').textContent,/擦除风险范围|fsbl/);
    assert.match(h.get('fl-select').textContent,/预览固件写入与擦除范围/);
    h.get('fl-select').click();
    const preview=h.take('/api/flash-selection');
    assert.equal(preview.payload.preview,true);
    assert.equal(preview.payload.plan_id,undefined);
    assert.equal(preview.payload.id,task.id);
  }
});

test('BootROM preparation cannot acquire a hidden storage-write scope', async () => {
  const h = harness(), target = {target_id: 'brom-invalid', target_generation: 'brom-one'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks: []}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities: {...capabilities, supported: true,
    preparable: true, modes: ['partitions'], storages: []}}); await drain();
  h.get('fl-artifact').value = artifact.id; h.get('fl-artifact').emit('change'); h.get('fl-plan').click();
  h.take('/api/flash-plan').resolve({requires_prepare: true, plan: {id: 'unsafe', ready: false,
    write_layout: false, writes: [{storage: 'disk-a', partition: 'rootfs', size: 32}]}}); await drain();
  assert.equal(h.get('fl-start').disabled, true);
  assert.match(h.get('fl-status').textContent, /准备计划包含存储写入/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('detect again leaves completed history behind and probes the current USB identity', async () => {
  const h=harness(),target={target_id:'re-entered',target_generation:'new-bootrom',serial:''};
  const old={id:'last-write',kind:'flash',state:'completed',board_targets:['OLD-SN'],
    flash_targets:[{target_id:target.target_id,generation:'old-loader'}],progress:{},flash:{}};
  h.api.open({...target},old);await drain();
  h.take('/api/flash-capabilities').resolve({error:'USB flash target board identity changed'},403);await drain();
  assert.match(h.get('fl-status').textContent,/identity changed/);
  h.get('fl-discover').click();h.take('/api/flash-discover').resolve({targets:[target]});await drain();
  h.take('/api/tasks').resolve({tasks:[old]});await drain();
  const probe=h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation,'new-bootrom');assert.equal('serial' in probe.payload,false);
  probe.resolve({target:{...target,serial:'CURRENT-SN'},capabilities});await drain();
  assert.equal(h.get('fl-files').disabled,false);assert.equal(h.get('fl-task-status').textContent,'');
  h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');h.get('fl-plan').click();
  const preview=h.take('/api/flash-plan');assert.equal(preview.payload.serial,'CURRENT-SN');
  assert.equal(preview.payload.target_generation,'new-bootrom');
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('explicit target selection ignores a saved completed preview and other terminal tasks', async () => {
  const storage=new Map([['decklab-flash-task:usb-next','saved-preview']]),h=harness(storage);
  const target={target_id:'usb-next',target_generation:'new-connection',serial:'NEW-SN'};
  const preview={id:'previous-preview',request_id:'saved-preview',kind:'flash-preview',state:'completed',
    updated:Date.now()/1000,result:{plan:{id:'old-plan',writes:[{storage:'disk-a',partition:'rootfs',size:32}]}}};
  h.api.discover();h.take('/api/flash-discover').resolve({targets:[target,{target_id:'other-usb'}]});await drain();
  h.get('fl-device').value=target.target_id;h.get('fl-device').emit('change');
  h.take('/api/task?request_id=').resolve({task:preview});await drain();
  h.take('/api/tasks').resolve({tasks:[preview,{id:'cancelled-write',kind:'flash',state:'cancelled'},
    {id:'failed-inspect',kind:'flash-inspect',state:'failed'}]});await drain();
  const probe=h.take('/api/flash-target');assert.equal(probe.payload.target_generation,'new-connection');
  probe.resolve({target,capabilities});await drain();
  assert.equal(h.get('fl-start').disabled,true);assert.equal(h.get('fl-files').disabled,false);
  assert.equal(storage.has('decklab-flash-task:usb-next'),false);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-plan'||r.url==='/api/task-start'),false);
});

test('refresh finds a prepared task before USB probing and preserves its original generation for selection', async () => {
  const h = harness(), target = {target_id: 're-enumerated', target_generation: 'loader-new', label: 'New loader'};
  const original = {id: 'original-preparation', kind: 'flash', state: 'running', board_targets: [],
    flash_targets: [{target_id: target.target_id, generation: 'brom-initial'}],
    progress: {phase: 'awaiting-selection'}, flash: {inspection: {layout_digest: 'actual', storages: capabilities.storages},
      payload_candidates: [artifact]}};
  h.api.discover(); h.take('/api/flash-discover').resolve({targets: [target]}); await drain();
  const history = h.take('/api/tasks');
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'), false);
  history.resolve({tasks: [original]}); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'), false, 'endpoint remains owned by the original task');
  assert.match(h.take('/api/flash-events').url, /target_generation=brom-initial/);
  const row = partitionRows(h)[0]; choosePartitionArtifact(row, artifact.id);
  h.get('fl-select').click(); const preview = h.take('/api/flash-selection');
  assert.equal(preview.payload.id, original.id); assert.equal(preview.payload.target_generation, 'brom-initial');
  preview.resolve({plan: {id: 'original-selection', writes: [{storage: row.storageId, partition: row.partitionId, size: 32}]}}); await drain();
  h.get('fl-select').click(); const commit = h.take('/api/flash-selection');
  assert.equal(commit.payload.id, original.id); assert.equal(commit.payload.target_generation, 'brom-initial');
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('an unavailable executor can still show a disconnected recovery target and release the original task', async () => {
  const h = harness(), target = {target_id: 'disconnected', target_generation: 'fresh-list', present: false};
  const original = {id: 'retained-recovery', kind: 'flash', state: 'failed', board_targets: [],
    flash_targets: [{target_id: target.target_id, generation: 'original-generation'}], progress: {},
    flash: {recovery_required: true, attempt_id: 'original-attempt', write_result: 'unknown-or-partial'}};
  h.api.discover(); h.take('/api/flash-discover').resolve({available: false, targets: [target]}, 503); await drain();
  assert.match(h.get('fl-device').textContent, /设备未连接，原任务待处理/);
  h.take('/api/tasks').resolve({tasks: [original]}); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'), false);
  h.get('fl-recovery-reason').value = 'Checked the original external process is stopped';
  h.get('fl-recovery-reason').emit('input'); h.get('fl-release').click();
  const release = h.take('/api/flash-recovery');
  assert.equal(release.payload.target_generation, 'original-generation');
  assert.equal(release.payload.id, original.id);
  release.resolve({task: recoveredAttempt(original, release.payload.reason)}); await drain();
  assert.equal(h.get('fl-plan').disabled, true, 'a task snapshot cannot submit a new flash');
  assert.equal(h.get('fl-files').disabled, true);
  assert.equal(h.get('fl-discover').disabled, false);
});

test('a maintainer releases only their own USB recovery hold and reads the original receipt after a lost reply', async () => {
  const actor = 'shared-agent/0123456789abcdef';
  const target = {target_id:'disconnected', target_generation:'new-generation', present:false};
  const failed = {id:'scoped-recovery', kind:'flash', actor, state:'failed', board_targets:[board.serial],
    flash_targets:[{target_id:target.target_id, generation:'original-generation'}], progress:{},
    flash:{recovery_required:true, attempt_id:'original-attempt', write_result:'unknown-or-partial'}};
  const other = harness(new Map(), {maintenanceActor:() => 'shared-agent/1111111111111111'});
  other.api.open(target, failed); await drain();
  assert.equal(other.get('fl-recovery-field').hidden, true);

  const h = harness(new Map(), {maintenanceActor:() => actor});
  h.api.open(target, failed); await drain();
  h.get('fl-recovery-reason').value = 'Confirmed original process stopped';
  h.get('fl-recovery-reason').emit('input'); h.get('fl-release').click();
  const release = h.take('/api/flash-recovery');
  assert.equal(release.payload.target_generation, 'original-generation');
  release.reject(new Error('lost recovery receipt')); await drain();
  const final = recoveredAttempt(failed, release.payload.reason);
  final.flash.recovery_confirmation.actor = actor;
  h.take('/api/task?id=scoped-recovery').resolve({task:final}); await drain();
  assert.equal(h.get('fl-recovery-field').hidden, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-recovery'), false);
});

test('awaiting-selection upload carries the original task id and does not create another preparation', async () => {
  const h = harness(), target = {target_id: 'upload-target', target_generation: 'new-loader'};
  const original = {id: 'upload-original', kind: 'flash', state: 'running', board_targets: [],
    flash_targets: [{target_id: target.target_id, generation: 'initial-brom'}], progress: {phase: 'awaiting-selection'},
    flash: {inspection: {layout_digest: 'live', storages: capabilities.storages}, payload_candidates: [artifact]}};
  h.api.open(target, original); await drain();
  h.get('fl-files').files = [{name: 'payload.bin', size: 3, slice: () => ({arrayBuffer: async () => new Uint8Array([1, 2, 3]).buffer})}];
  assert.equal(h.get('fl-files').disabled, false);
  h.get('fl-files').emit('change'); const create = h.take('/api/artifact-create');
  assert.equal(create.payload.task_id, original.id);
  assert.equal(create.payload.target_generation, 'initial-brom');
  create.resolve({artifact: {id: 'new-payload', size: 3}}); await drain();
  const append = h.take('/api/artifact-append');
  assert.equal('task_id' in append.payload, false);
  append.resolve({artifact: {received: 3}}); await drain();
  h.take('/api/artifact-seal').resolve({artifact: {id: 'new-payload', name: 'payload.bin', size: 3, sha256: 'e'.repeat(64)}}); await drain();
  assert.match(h.get('fl-status').textContent, /原任务选择实际分区/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-target'), false);
});


test('unavailable USB connection shows its diagnostic and unknown readback without enabling writes', async () => {
  const h = harness(), target = {target_id:'io-target', target_generation:'one', mode:'unknown'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{supported:false, mode:'unknown',
    reason:'target-unavailable', diagnostic:'flush read error: -1', can_upload:true,
    storages:[], modes:['partitions'], readback_supported:false, artifacts:[artifact]}}); await drain();
  assert.match(h.get('fl-status').textContent, /无法打开 USB 下载连接/);
  assert.match(h.get('fl-status').textContent, /flush read error: -1/);
  assert.match(h.get('fl-verify').title, /回读支持待确认/);
  assert.doesNotMatch(h.get('fl-status').textContent, /已进入下载模式|不支持写后回读/);
  assert.match(h.get('fl-partition-setup-note').textContent, /USB 连接尚未就绪/);
  h.get('fl-artifact').value=artifact.id; h.get('fl-artifact').emit('change');
  assert.equal(h.get('fl-plan').disabled,true);
  assert.equal(h.get('fl-start').disabled,true);
  assert.equal(h.get('fl-files').disabled,false);
  assert.equal(h.get('fl-discover').hidden,false);
});

test('URL import runs on backend and only a completed sealed image becomes selectable', async () => {
  const h = harness(); await open(h);
  h.get('fl-url').value = 'https://images.example/bootfs.ext4?signature=private';
  h.get('fl-url-sha256').value = 'A'.repeat(64);
  h.get('fl-download').click();
  const submitted = h.take('/api/image-download');
  assert.equal(submitted.payload.sha256, 'a'.repeat(64));
  assert.equal(submitted.payload.serial, board.serial);
  assert.ok(submitted.payload.request_id);
  assert.equal(h.get('fl-plan').disabled, true);
  submitted.resolve({task: {id:'download-1', state:'running'}}); await drain();
  assert.equal(h.get('fl-download-cancel').hidden, false);
  const downloaded = {id:'url-image', name:'bootfs.ext4', size:32, sha256:'a'.repeat(64), state:'ready'};
  h.take('/api/task?id=download-1').resolve({task:{id:'download-1', state:'completed', result:{artifact:downloaded}}});
  await drain();
  assert.equal(h.get('fl-artifact').value, 'url-image');
  assert.equal(h.get('fl-mode').value, 'partitions');
  assert.equal(h.get('fl-start').disabled, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('lost URL submission reuses its original request and cancellation does not cancel flashing', async () => {
  const h = harness(); await open(h);
  h.get('fl-url').value = 'https://images.example/opensbi.itb';
  h.get('fl-download').click(); const first = h.take('/api/image-download');
  first.reject(new Error('network lost')); await drain();
  h.get('fl-download').click(); const again = h.take('/api/image-download');
  assert.equal(again.payload.request_id, first.payload.request_id);
  again.resolve({task:{id:'download-original', state:'running'}}); await drain();
  h.get('fl-download-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.payload.id, 'download-original');
  assert.equal(h.get('fl-download-cancel').disabled, true);
  h.get('fl-download-cancel').emit('click');
  assert.equal(h.requests.some(r => r.url === '/api/task-cancel'), false);
  h.take('/api/task?id=download-original').resolve({task:{id:'download-original', state:'cancelled'}});
  await drain();
  h.api.open({key:'other-board', serial:'SN-2'}, null, false, 'ram');
  h.take('/api/flash-capabilities').resolve({...capabilities, ram_boot_supported:true});
  await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const status = h.get('fl-status').textContent;
  cancel.reject(new Error('delayed download cancellation'));
  await drain();
  assert.equal(h.get('fl-status').textContent, status);
  assert.equal(h.get('fl-download-cancel').hidden, true);
});

test('refresh resumes the same backend image download without submitting another import', async () => {
  const storage = new Map(), first = harness(storage); await open(first);
  first.get('fl-url').value = 'https://images.example/opensbi.itb'; first.get('fl-download').click();
  first.take('/api/image-download').resolve({task:{id:'persistent-image-task', kind:'image-download', state:'running'}}); await drain();
  const downloadReference = 'decklab-image-download:SN-1';
  assert.equal(storage.get(downloadReference), 'persistent-image-task');
  const refreshed = harness(storage); await open(refreshed);
  const resumed = refreshed.take('/api/task?id=persistent-image-task');
  resumed.resolve({task:{id:'persistent-image-task', kind:'image-download', state:'running'}}); await drain();
  assert.equal(refreshed.requests.some(entry => entry.url === '/api/image-download'), false);
  refreshed.take('/api/task?id=persistent-image-task').resolve({task:{id:'persistent-image-task', kind:'image-download', state:'completed',
    result:{artifact:{id:'restored-image',name:'opensbi.itb',size:16,sha256:'b'.repeat(64),state:'ready'}}}}); await drain();
  assert.equal(refreshed.get('fl-artifact').value,'restored-image');
  assert.equal(storage.has(downloadReference),false);
  assert.equal(JSON.parse(storage.get('decklab-flash-image')).id,'restored-image');
});

test('a transient lookup failure on refresh retains the download and cancels only its confirmed task', async () => {
  const key = 'decklab-image-download:SN-1', id = 'pending-download';
  const storage = new Map([[key,id]]), h = harness(storage); await open(h);
  h.take('/api/task?id=' + id).resolve({error:'temporarily unavailable'},503); await drain();
  assert.equal(storage.get(key),id);
  assert.equal(h.get('fl-download-cancel').hidden,true);
  const retry = [...h.timers.values()].pop(); retry();
  h.take('/api/task?id=' + id).resolve({task:{id,kind:'image-download',state:'running'}}); await drain();
  assert.equal(h.get('fl-download-cancel').hidden,false);
  h.get('fl-download-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.payload.id,id);
  cancel.reject(new Error('response lost')); await drain();
  h.take('/api/task?id=' + id).resolve({task:{id,kind:'image-download',state:'cancelled'}}); await drain();
  assert.equal(storage.has(key),false);
  assert.equal(h.get('fl-download-cancel').hidden,true);
  assert.equal(h.paths.includes('/api/image-download'),false);
  assert.equal(h.paths.filter(path => path === '/api/task-cancel').length,1);
});

test('download lookup stops on denied or missing receipts and cannot adopt a stale response', async () => {
  const key = 'decklab-image-download:SN-1', id = 'prior-download';
  for (const code of [401, 403, 404]) {
    const storage = new Map([[key,id]]), h = harness(storage); await open(h);
    const n = h.timers.size;
    h.take('/api/task?id=' + id).resolve({error:'unavailable'},code); await drain();
    assert.equal(storage.has(key),false);
    assert.equal(h.timers.size,n);
    assert.equal(h.get('fl-download-cancel').hidden,true);
  }
  const storage = new Map([[key,id]]), h = harness(storage); await open(h);
  h.take('/api/task?id=' + id).reject(new Error('offline')); await drain();
  const retry = [...h.timers.values()].pop(); retry();
  const late = h.take('/api/task?id=' + id);
  h.api.open({key:'board-2',serial:'SN-2'});
  h.take('/api/flash-capabilities').resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  late.resolve({task:{id,kind:'image-download',state:'running'}}); await drain();
  assert.equal(h.get('fl-download-cancel').hidden,true);
  assert.equal(storage.get(key),id);
  assert.equal(h.paths.filter(path => path === '/api/task').length,2);
  assert.equal(h.paths.includes('/api/image-download'),false);
});

test('a running download releases the controls if the original task is no longer accessible', async () => {
  const key = 'decklab-image-download:SN-1', id = 'hidden-download';
  const storage = new Map([[key,id]]), h = harness(storage); await open(h);
  h.take('/api/task?id=' + id).resolve({task:{id,kind:'image-download',state:'running'}}); await drain();
  assert.equal(h.get('fl-download-cancel').hidden,false);
  const n = h.timers.size;
  h.take('/api/task?id=' + id).resolve({error:'unavailable'},403); await drain();
  assert.equal(storage.has(key),false);
  assert.equal(h.timers.size,n);
  assert.equal(h.get('fl-download-cancel').hidden,true);
  assert.equal(h.get('fl-files').disabled,false);
});

test('a finished download recovered after a disconnect uses its sealed receipt without a second fetch', async () => {
  const key = 'decklab-image-download:SN-1', id = 'finished-download';
  const storage = new Map([[key,id]]), h = harness(storage); await open(h);
  h.take('/api/task?id=' + id).reject(new Error('offline')); await drain();
  const retry = [...h.timers.values()].pop(); retry();
  const ready = {...artifact,id:'restored',state:'ready'};
  h.take('/api/task?id=' + id).resolve({task:{id,kind:'image-download',state:'completed',result:{artifact:ready}}});
  await drain();
  assert.equal(h.get('fl-artifact').value,ready.id);
  assert.equal(storage.has(key),false);
  assert.equal(h.paths.filter(path => path === '/api/task').length,2);
  assert.equal(h.paths.includes('/api/image-download'),false);
});

test('low controller space in a download or disk inventory is distinct from a full target partition', async () => {
  const h = harness(); await open(h);
  h.get('fl-url').value = 'https://images.example/bootfs.ext4'; h.get('fl-download').click();
  const task = {id:'low-space',kind:'image-download',state:'running'};
  h.take('/api/image-download').resolve({task}); await drain();
  h.take('/api/task?id=low-space').resolve({task:{...task,state:'failed',error:'insufficient free space for artifact'}});
  await drain();
  assert.match(h.get('fl-status').textContent,/控制机.*暂存.*可用空间/);
  const target = '介质或分区空间不足。请核对镜像的分区大小，或使用容量更大的卡。';
  for (const [operation, error, hint] of [
    ['storage-inventory', 'insufficient free space or cache quota', /控制机.*缓存.*额度/],
    ['normal', target, /介质或分区空间不足/],
  ]) {
    const c = harness();
    c.api.open(board, {id:'space',kind:'flash',state:'failed',error,flash:{operation,write_result:'not-started'}});
    c.take('/api/flash-capabilities').resolve(capabilities); await drain();
    assert.match(c.get('fl-task-status').textContent,hint);
    assert.equal(c.paths.includes('/api/task-start'),false);
  }
});

test('a confirmed failed import permits an explicit new download request', async () => {
  const h = harness(); await open(h); h.get('fl-url').value = 'https://images.example/opensbi.itb';
  h.get('fl-download').click(); const first = h.take('/api/image-download');
  first.resolve({task:{id:'failed-image',state:'running'}}); await drain();
  h.take('/api/task?id=failed-image').resolve({task:{id:'failed-image',state:'failed',error:'fixture download failure'}}); await drain();
  h.get('fl-download').click(); const next = h.take('/api/image-download');
  assert.notEqual(next.payload.request_id, first.payload.request_id);
});


const norTarget = {target_id:'nor-fixture', target_generation:'brom-original', label:'模拟 NOR'};
const norBackup = {artifact:{id:'b'.repeat(24), name:'nor-before.bin', size:8388608, sha256:'1'.repeat(64)},
  partitions:[{name:'opensbi', offset:1769472, size:393216, content:{version:'OpenSBI v1.6',version_state:'identified',
    size:393216,sha256:'2'.repeat(64)}}, {name:'env',offset:655360,size:65536,content:{version_state:'not-applicable',sha256:'3'.repeat(64)}}]};
const norReady = {id:'nor-task',kind:'flash',state:'running',flash_targets:[{target_id:norTarget.target_id,generation:norTarget.target_generation}],
  progress:{phase:'awaiting-selection'},flash:{operation:'nor-workspace',nor_before:norBackup,write_result:'not-started',
    inspection:{layout_digest:'nor-live',storages:[{id:'active',label:'NOR',size:8388608,partitions:[
      {name:'opensbi',offset:1769472,size:393216},{name:'env',offset:655360,size:65536}]}]},payload_candidates:[artifact]}};

test('reopening a prepared task restores reset capability without probing or changing selections', async () => {
  const h=harness();h.api.open(norTarget,norReady);await drain();
  assert.equal(h.get('fl-reset-after').disabled,true);
  const query=h.take('/api/flash-capabilities');
  assert.match(query.url,/target_id=nor-fixture/);assert.doesNotMatch(query.url,/target_generation=/);
  h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
  const row=partitionRows(h)[0];choosePartitionArtifact(row, artifact.id);
  query.resolve({...capabilities,supported:false,reset_after_supported:true});await drain();
  assert.equal(h.get('fl-reset-after').disabled,false);
  assert.equal(h.get('fl-mode').value,'partitions');assert.equal(row.checkbox.checked,true);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-target'||r.url==='/api/task-start'),false);
  h.get('fl-reset-after').checked=true;h.get('fl-reset-after').emit('change');
  h.get('fl-select').click();const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.reset_after,true);assert.equal(preview.payload.target_generation,'brom-original');
  preview.resolve({plan:{id:'restored-reset-plan',reset_after:true,writes:[{storage:'active',partition:'opensbi',size:32}]}});await drain();
  const poll=[...h.timers.values()][0];poll();await drain();
  h.take('/api/task?id=').resolve({task:{...norReady,progress:{phase:'writing'}}});await drain();
  assert.equal(h.get('fl-reset-after').disabled,true);
  assert.equal(h.requests.some(r=>r.url.startsWith('/api/flash-capabilities')),false);
});

test('changing reviewed NOR write options previews the original prepared task again', async () => {
  const h = harness(); h.api.open(norTarget, norReady); await drain();
  h.take('/api/flash-capabilities?').resolve({...capabilities, nor_workspace_supported:true}); await drain();
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  choosePartitionArtifact(partitionRows(h)[0], artifact.id);
  h.get('fl-select').click();
  const initial = h.take('/api/flash-selection');
  const reviewed = {id:'reviewed-before-option-change', writes:[{storage:'active', partition:'opensbi', size:32}]};
  initial.resolve({plan:reviewed}); await drain();
  assert.equal(h.get('fl-select').disabled, false);

  h.get('fl-verify').value = 'if-supported'; h.get('fl-verify').emit('change');
  const refreshed = h.take('/api/flash-selection');
  assert.equal(refreshed.payload.preview, true);
  assert.equal(refreshed.payload.verify, 'if-supported');
  assert.equal(refreshed.payload.id, initial.payload.id);
  assert.equal(refreshed.payload.target_generation, initial.payload.target_generation);
  assert.equal(refreshed.payload.layout_digest, initial.payload.layout_digest);
  assert.deepEqual(refreshed.payload.selections, initial.payload.selections);
  assert.equal(refreshed.payload.request_id, undefined);
  assert.equal(h.get('fl-select').disabled, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
  refreshed.resolve({plan:{...reviewed, id:'reviewed-with-new-options'}}); await drain();
  h.get('fl-select').click();
  const confirmation = h.take('/api/flash-selection');
  assert.equal(confirmation.payload.plan_id, 'reviewed-with-new-options');
  assert.equal(confirmation.payload.id, norReady.id);
  assert.ok(confirmation.payload.request_id);
});

test('prepared partition confirmation keeps its request ID when a different task is echoed', async () => {
  const h = harness(); h.api.open(norTarget, norReady); await drain();
  h.take('/api/flash-capabilities?').resolve({...capabilities, nor_workspace_supported:true}); await drain();
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  choosePartitionArtifact(partitionRows(h)[0], artifact.id);
  h.get('fl-select').click();
  h.take('/api/flash-selection').resolve({plan:{id:'reviewed', writes:[{storage:'active', partition:'opensbi', size:32}]}});
  await drain();
  h.get('fl-select').click(); const admitted = h.take('/api/flash-selection');
  admitted.resolve({task:{...norReady, id:'different-task', progress:{phase:'writing'}}}); await drain();
  assert.match(h.get('fl-task-id').textContent, /nor-task/);
  assert.match(h.get('fl-status').textContent, /选择提交结果未确认/);
  h.get('fl-select').click(); const retry = h.take('/api/flash-selection');
  assert.equal(retry.payload.id, norReady.id);
  assert.equal(retry.payload.request_id, admitted.payload.request_id);
  assert.equal(retry.payload.plan_id, 'reviewed');
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('a BootROM NOR workspace uses the verified loader connection for preview and confirmation', async () => {
  const h=harness(), original='1'.repeat(24), loader='2'.repeat(24);
  const target={...norTarget,target_generation:original,mode:'bootrom'};
  const task={...norReady,flash_targets:[{target_id:target.target_id,generation:original}],
    flash:{...norReady.flash,target_id:target.target_id,target_generation:original,
      native_execute:'native-ready-flash-v1',bootrom_workspace:true,prepared_target_generation:loader}};
  h.api.open(target,{...task,progress:{phase:'preparing-loader'}});await drain();

  const poll=[...h.timers.values()][0];poll();
  h.take('/api/task?id=').resolve({task:{...task,flash:{...task.flash,prepared_loader_observed:true}}});await drain();
  choosePartitionArtifact(partitionRows(h)[0],artifact.id);h.get('fl-select').click();
  const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.id,norReady.id);assert.equal(preview.payload.target_generation,loader);
  preview.resolve({plan:{id:'prepared-loader-plan',writes:[{storage:'active',partition:'opensbi',size:32}]}});
  await drain();
  h.get('fl-select').click();
  const confirm=h.take('/api/flash-selection');
  assert.equal(confirm.payload.id,norReady.id);assert.equal(confirm.payload.target_generation,loader);
});

test('history recovery restores reset capability and late capability results cannot cross devices', async () => {
  const h=harness();h.api.open(norTarget);h.take('/api/tasks').resolve({tasks:[norReady]});await drain();
  const stale=h.take('/api/flash-capabilities');
  h.api.open({...norTarget,target_id:'other-target'}, {...norReady,id:'other-task',
    flash_targets:[{target_id:'other-target',generation:'other-generation'}]});await drain();
  const current=h.take('/api/flash-capabilities');
  current.resolve({...capabilities,reset_after_supported:false});await drain();
  stale.resolve({...capabilities,reset_after_supported:true});await drain();
  assert.equal(h.get('fl-reset-after').disabled,true);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-target'||r.url==='/api/task-start'),false);
});

test('image-free NOR preparation posts no payload or write scope and recovers an uncertain submission', async () => {
  const h=harness();h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:{...capabilities,artifacts:[],storages:[],
    nor_workspace_supported:true,preparable:true,modes:['partitions']}});await drain();
  assert.equal(h.get('fl-read-nor').disabled,false);
  assert.equal(h.get('fl-mode').value,'partitions');assert.equal(h.get('fl-verify').value,'none');
  h.get('fl-read-nor').click();const request=h.take('/api/task-start');
  assert.equal(request.payload.kind,'nor-backup');assert.equal(request.payload.target_generation,'brom-original');
  assert.equal('artifact_id' in request.payload,false);assert.equal('plan_id' in request.payload,false);
  request.reject(new Error('lost response'));await drain();
  assert.equal(h.get('fl-read-nor').disabled,true);assert.equal(h.get('fl-recover').hidden,false);
  assert.equal(h.get('fl-files').disabled,true);
  h.get('fl-read-nor').click();assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-recover').click();h.take('/api/task?request_id=').resolve({task:{...norReady,flash:{...norReady.flash,request_id:request.payload.request_id}}});await drain();
  assert.match(h.get('fl-task-id').textContent,/nor-task/);
  assert.equal(h.get('fl-recover').hidden,true);
});

test('NOR partition comparison shows real backup versions and file metadata after preview in the original task', async () => {
  const h=harness();h.api.open(norTarget,norReady);await drain();
  assert.match(h.get('fl-partitions').textContent,/OpenSBI v1.6/);
  assert.match(h.get('fl-partitions').textContent,/配置内容，无软件版本/);
  assert.match(h.get('fl-backups').textContent,/写前整片备份/);
  const link=h.get('fl-backups').children[0].children[1];
  assert.match(link.getAttribute('href'),/artifact-download\?id=bbbbbbbbbbbbbbbbbbbbbbbb/);
  assert.equal(h.get('fl-progress').hidden,true);
  assert.match(h.get('fl-progress-text').textContent,/等候核对写入范围/);
  const row=partitionRows(h)[0];
  assert.equal(row.artifactSelect.hidden,true);
  assert.equal(row.payload.textContent,'');
  assert.doesNotMatch(h.get('fl-results').textContent,/未开始|未请求|启动结果/);
  choosePartitionArtifact(row, artifact.id);assert.equal(row.artifactSelect.hidden,false);h.get('fl-select').click();
  const preview=h.take('/api/flash-selection');assert.equal(preview.payload.id,'nor-task');
  assert.equal(preview.payload.target_generation,'brom-original');
  preview.resolve({plan:{id:'new-partition-plan',write_layout:false,writes:[{storage:'active',partition:'opensbi',size:32}],
    payload_metadata:[{storage:'active',partition:'opensbi',content:{version:'OpenSBI v1.7',version_state:'identified',sha256:'4'.repeat(64),size:32}}]}});await drain();
  assert.match(row.payload.textContent,/OpenSBI v1.7/);assert.equal(row.checkbox.checked,true);
  assert.match(row.payload.textContent,/载荷 SHA-256.*32.*字节/);
  h.get('fl-select').click();const commit=h.take('/api/flash-selection');
  assert.equal(commit.payload.id,'nor-task');assert.equal(commit.payload.plan_id,'new-partition-plan');
  assert.equal('selections' in commit.payload,false);
});

test('NOR readout refreshes facts without a new backup id and only links server artifact IDs', async () => {
  const h=harness(), id='https://example.test/not-a-board-artifact';
  const backup={...norBackup,artifact:{...norBackup.artifact,id}};
  const current={...norReady,flash:{...norReady.flash,nor_before:backup}};
  h.api.open(norTarget,current);await drain();
  assert.match(h.get('fl-nor-current').textContent,/OpenSBI v1\.6/);
  assert.equal(h.get('fl-backups').children[0].children.length,1);
  const [poll]=h.timers.values();poll();
  const updated={...backup,partitions:backup.partitions.map((part,index) =>
    index ? part : {...part,content:{...part.content,version:'OpenSBI v1.7'}})};
  h.take('/api/task?id=nor-task').resolve({task:{...current,flash:{...current.flash,nor_before:updated}}});
  await drain();
  assert.match(h.get('fl-nor-current').textContent,/OpenSBI v1\.7/);
  assert.doesNotMatch(h.get('fl-nor-current').textContent,/OpenSBI v1\.6/);
  assert.equal(h.get('fl-backups').children[0].children.length,1);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.url==='/api/flash-selection'),false);
});

test('NOR preview compares replacement-file length before writing and clears it when changing files', async () => {
  const h=harness();h.api.open(norTarget,norReady);await drain();
  let row=partitionRows(h)[0];
  choosePartitionArtifact(row, artifact.id);
  h.get('fl-select').click();
  const comparison={size:32,sha256:artifact.sha256,expected_sha256:artifact.sha256,matches:true,
    phase:'before',backup_id:norBackup.artifact.id,backup_sha256:norBackup.artifact.sha256};
  h.take('/api/flash-selection').resolve({plan:{id:'comparison-plan',write_layout:false,
    writes:[{storage:'active',partition:'opensbi',size:32}],payload_metadata:[{
      storage:'active',partition:'opensbi',sha256:artifact.sha256,
      content:{version:'OpenSBI v1.7',size:32,sha256:artifact.sha256},board_comparison:comparison}]}});await drain();
  assert.match(row.current.textContent,/与替换文件一致.*32.*字节/);
  assert.match(row.current.textContent,/按替换文件长度 SHA-256.*32.*字节/);
  assert.match(row.current.textContent,/板上备份.*aaaa.*替换文件.*aaaa/);
  assert.match(row.current.textContent,/整分区 SHA-256.*393216.*字节/);
  assert.equal(row.checkbox.checked,true,'comparison never changes the reviewed write scope');
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-cache').click();h.chooseImage({...artifact,id:'different-file',name:'opensbi.itb',sha256:'5'.repeat(64)});
  row=partitionRows(h)[0];
  assert.doesNotMatch(row.current.textContent,/与替换文件一致|与替换文件不同|按替换文件长度/);
  assert.match(row.current.textContent,/整分区 SHA-256/);
});

test('NOR preview reports unequal bytes and rejects comparisons from another backup or payload', async () => {
  for (const changed of [{matches:false},{backup_id:'wrong-backup'},{expected_sha256:'9'.repeat(64)}]) {
    const h=harness();h.api.open(norTarget,norReady);await drain();
    const row=partitionRows(h)[0];
    choosePartitionArtifact(row, artifact.id);
    h.get('fl-select').click();
    const comparison={size:32,sha256:'6'.repeat(64),expected_sha256:artifact.sha256,matches:false,
      phase:'before',backup_id:norBackup.artifact.id,backup_sha256:norBackup.artifact.sha256,...changed};
    h.take('/api/flash-selection').resolve({plan:{id:'comparison-plan',writes:[{storage:'active',partition:'opensbi'}],
      payload_metadata:[{storage:'active',partition:'opensbi',sha256:artifact.sha256,
        content:{size:32,sha256:artifact.sha256},board_comparison:comparison}]}});await drain();
    if (changed.matches===false) assert.match(row.current.textContent,/与替换文件不同.*32.*字节/);
    else assert.doesNotMatch(row.current.textContent,/与替换文件一致|与替换文件不同/);
  }
});

test('NOR readback distinguishes full partition digest from exact payload-range comparison', async () => {
  const h=harness(),content={size:393216,sha256:'a'.repeat(64),version:'OpenSBI v1.7',
    payload_comparison:{size:80,sha256:'b'.repeat(64),expected_sha256:'b'.repeat(64),matches:true}};
  const after={...norBackup,partitions:[{name:'opensbi',size:393216,content}],artifact:{...norBackup.artifact,id:'c'.repeat(24)}};
  h.api.open(norTarget,{...norReady,state:'completed',flash:{...norReady.flash,nor_after:after}});await drain();
  assert.match(h.get('fl-partitions').textContent,/整分区 SHA-256.*393216.*字节/);
  assert.match(h.get('fl-partitions').textContent,/与本次载荷一致.*80.*字节/);
  assert.match(h.get('fl-partitions').textContent,/载荷范围 SHA-256.*80.*字节/);
  assert.match(h.get('fl-partitions').textContent,/板上回读.*bbbb.*本次载荷.*bbbb/);
  h.api.open(norTarget,{...norReady,state:'failed',flash:{...norReady.flash,nor_after:{...after,partitions:[
    {name:'opensbi',size:393216,content:{...content,payload_comparison:{...content.payload_comparison,matches:false}}}]}}});await drain();
  assert.match(h.get('fl-partitions').textContent,/与本次载荷不同/);
});

test('NOR byte progress and readback failures remain separate from completed writes', async () => {
  const h=harness();h.api.open(norTarget,{...norReady,state:'failed',error:'readback mismatch',
    progress:{phase:'verifying-nor',done:4194304,total:8388608},flash:{...norReady.flash,
      write_result:'completed',verify_result:'failed',nor_after:{...norBackup,artifact:{...norBackup.artifact,id:'c'.repeat(24)}}}});await drain();
  assert.equal(h.get('fl-progress').value,4194304);assert.equal(h.get('fl-progress').max,8388608);
  assert.match(h.get('fl-progress-text').textContent,/回读整片 NOR 并校验.*50%/);
  assert.match(h.get('fl-results').textContent,/写入结果.*已完成/);assert.match(h.get('fl-results').textContent,/校验结果.*失败/);
  assert.match(h.get('fl-backups').textContent,/写后整片回读/);
  assert.equal(h.get('fl-current-heading').textContent,'写后回读内容');
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('URL payload import during NOR selection carries the original task generation', async () => {
  const h=harness();h.api.open(norTarget,norReady);await drain();
  assert.equal(h.get('fl-download').disabled,false);
  h.get('fl-url').value='https://firmware.example/opensbi.itb';h.get('fl-download').click();
  const download=h.take('/api/image-download');assert.equal(download.payload.task_id,'nor-task');
  assert.equal(download.payload.target_generation,'brom-original');
});

test('full package is the NOR default and never carries hidden partition selections', async () => {
  const h=harness();h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,nor_workspace_supported:true,preparable:true});await drain();
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  assert.equal(h.get('fl-mode').value,'full');assert.equal(h.get('fl-read-nor').hidden,true);
  assert.equal(h.get('fl-verify').value,'none');
  h.get('fl-artifact').value=artifact.id;h.get('fl-artifact').emit('change');
  const disabled=partitionRows(h)[0];assert.equal(disabled.checkbox.disabled,true);
  choosePartitionArtifact(disabled, artifact.id);
  h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
  assert.equal(partitionRows(h)[0].checkbox.checked,false,'a change from the disabled control did not enter the partition selection');
  h.get('fl-mode').value='full';h.get('fl-mode').emit('change');
  h.get('fl-plan').click();
  const request=h.take('/api/flash-plan');assert.equal(request.payload.mode,'full');assert.deepEqual(request.payload.selections,[]);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('select all maps the package to every partition, deselection stays scoped and full mode drops the checks', async () => {
  const pkg={...artifact,id:'full-package',name:'firmware.tar.gz'},h=harness();h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities,artifacts:[pkg]});await drain();h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.get('fl-artifact').value=pkg.id;h.get('fl-artifact').emit('change');
  h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
  h.get('fl-all-partitions').checked=true;h.get('fl-all-partitions').emit('change');
  const rows=partitionRows(h);assert.ok(rows.every(row=>row.checkbox.checked&&row.artifactSelect.value===pkg.id));
  h.get('fl-plan').click();const selected=h.take('/api/flash-plan');assert.equal(selected.payload.selections.length,2);
  selected.resolve({error:'fixture preview failure'},409);await drain();
  checkPartition(rows[0], false);assert.equal(h.get('fl-all-partitions').indeterminate,true);
  h.get('fl-mode').value='full';h.get('fl-mode').emit('change');h.get('fl-plan').click();
  assert.deepEqual(h.take('/api/flash-plan').payload.selections,[]);
});

test('partition payload selection survives rereading the same range and expires if the range moves', async () => {
  const h = harness(); h.api.open(norTarget, norReady); await drain();
  const mode = h.get('fl-mode'); mode.value = 'partitions'; mode.emit('change');
  const storage = norReady.flash.inspection.storages[0];
  const row = partitionRows(h)[0];
  choosePartitionArtifact(row, artifact.id);
  row.chooseFile.click();
  async function reread(digest, offset) {
    const inspection = {layout_digest:digest, storages:[{...storage, partitions:[
      {...storage.partitions[0], offset}, storage.partitions[1]]}]};
    [...h.timers.values()].at(-1)();
    h.take('/api/task?id=').resolve({task:{...norReady, flash:{...norReady.flash, inspection}}});
    await drain();
  }
  await reread('same-range', storage.partitions[0].offset);
  assert.equal(partitionRows(h)[0].artifactSelect, row.artifactSelect);
  assert.equal(row.artifactSelect.value, artifact.id);
  assert.equal(row.checkbox.checked, true);
  await reread('new-range', storage.partitions[0].offset + 4096);
  assert.equal(partitionRows(h)[0].checkbox.checked, false);
  assert.equal(partitionRows(h)[0].artifactSelect.value, '');
  assert.throws(() => h.chooseImage({...artifact, id:'late-choice'}), /当前设备或任务状态已变化/);
  assert.equal(h.requests.some(request => request.url === '/api/task-start'), false);
});

test('selection preview errors survive task polling and clear when the user edits the selection', async () => {
  const h=harness();h.api.open(norTarget,norReady);await drain();
  h.get('fl-store').click();h.chooseImage(artifact);
  const row=partitionRows(h)[0];choosePartitionArtifact(row, artifact.id);
  h.get('fl-select').click();h.take('/api/flash-selection').resolve({error:'fixture layout rejected: mismatched-size'},409);await drain();
  assert.match(h.get('fl-status').textContent,/mismatched-size/);
  const poll=[...h.timers.values()][0];poll();await drain();
  h.take('/api/task?id=').resolve({task:{...norReady,flash:{...norReady.flash,selection_deadline:1900000000}}});await drain();
  assert.match(h.get('fl-status').textContent,/mismatched-size/);
  assert.match(h.get('fl-task-status').textContent,/确认剩余/);
  checkPartition(partitionRows(h)[0], false);assert.equal(h.get('fl-status').textContent,'');
});

test('pasting a URL downloads immediately and blur cannot submit it again after completion', async () => {
  const h=harness();await open(h);let prevented=false;
  const url='https://images.example/firmware.tar.gz';
  h.get('fl-url').emit('paste',{clipboardData:{getData:()=>url},preventDefault:()=>{prevented=true;}});
  const request=h.take('/api/image-download');assert.equal(prevented,true);assert.equal(request.payload.url,url);
  assert.equal(h.get('fl-download').hidden,true);
  request.resolve({task:{id:'pasted-image',state:'running'}});await drain();
  h.take('/api/task?id=pasted-image').resolve({task:{id:'pasted-image',state:'completed',result:{artifact:{...artifact,name:'firmware.tar.gz',state:'ready'}}}});await drain();
  assert.match(h.get('fl-source-summary').textContent,/firmware.tar.gz/);
  h.get('fl-url').emit('change');assert.equal(h.requests.some(r=>r.url==='/api/image-download'),false);
});

test('typed URL enters once on Enter and invalid or incomplete values do not submit', async () => {
  const h=harness();await open(h);
  h.get('fl-url').value='https://';h.get('fl-url').emit('change');assert.equal(h.requests.some(r=>r.url==='/api/image-download'),false);
  h.get('fl-url').value='https://images.example/opensbi.itb';h.get('fl-url-sha256').value='bad';
  h.get('fl-url').emit('keydown',{key:'Enter',preventDefault(){}});assert.match(h.get('fl-status').textContent,/SHA-256/);
  assert.equal(h.requests.some(r=>r.url==='/api/image-download'),false);
  h.get('fl-url-sha256').value='';h.get('fl-url').emit('keydown',{key:'Enter',preventDefault(){}});
  assert.equal(h.take('/api/image-download').payload.url,'https://images.example/opensbi.itb');
});

test('downloaded cache opens local files while the store can restore its last source', async () => {
  const h=harness();await open(h);h.get('fl-cache').click();assert.equal(h.imagePicker().source,'local');
  h.chooseImage(artifact);assert.match(h.get('fl-source-summary').textContent,/image.bin.*32 B/);
  h.get('fl-store').click();assert.equal(h.imagePicker().source,undefined);
});

test('normal URL download, fast flash and RAM boot have separate submission paths', async () => {
  const h = harness();
  h.api.open({}, null, false, 'ram'); await drain();
  assert.equal(h.get('flash-dialog').dataset.flow, 'ram');
  assert.equal(h.get('fl-image-title').textContent, '启动镜像');
  assert.equal(h.get('fl-ram-boot').hidden, false);
  assert.equal(h.get('fl-plan').hidden, true);
  assert.equal(h.get('fl-fast').hidden, true);
  h.api.open(null, null, false, 'fast'); await drain();
  assert.equal(h.get('fl-fast').hidden, false);
  assert.equal(h.get('fl-fast-start').hidden, false);
  assert.equal(h.get('fl-fast-start').disabled, true);
  assert.equal(h.get('fl-ram-boot').hidden, true);
  h.get('fl-fast-store').click();
  assert.equal(h.imagePicker().streamURL('https://repo.example/Buildroot-K3.zip'), false);
  assert.equal(h.imagePicker().streamURL('https://repo.example/os.img'), false);
  h.chooseImage({url:'https://repo.example/os.tar.gz'});
  assert.equal(h.get('fl-fast-url').value,'https://repo.example/os.tar.gz');
  h.api.open(null, null, false, 'normal'); await drain();
  assert.throws(() => h.chooseImage({url:'https://repo.example/another.tar.gz'}), /状态已变化/);
  assert.equal(h.get('fl-fast').hidden, true);
  assert.equal(h.get('fl-plan').hidden, false);
  h.get('fl-url-toggle').click();
  assert.equal(h.get('fl-url-panel').hidden, false);
  assert.equal(h.requests.some(request => request.payload), false);
});

test('URL store firmware selection stays in fast mode and selects NOR', async () => {
  const h = harness(); await openWithoutUSB(h, 'fast');
  h.get('fl-fast-store').click();
  assert.equal(h.imagePicker().streamFirmware,true);
  const fw = {url:'https://repo.example/firmware-k1.tar.gz',norFirmware:true};
  h.chooseImage(fw);
  assert.equal(h.get('flash-dialog').dataset.flow,'fast');
  assert.equal(h.get('fl-fast-url').value,fw.url);
  assert.equal(h.get('fl-fast-nor').checked,true);
  assert.equal(h.get('fl-fast-system').checked,false);
  assert.equal(h.get('fl-fast-disk-field').hidden,true);
  assert.equal(h.get('fl-fast-read-disks').hidden,false);
  assert.equal(h.requests.some(entry => entry.payload),false);
});

test('a store-identified firmware URL keeps manual choices until the operator replaces the image', async () => {
  const h = harness(); await openWithoutUSB(h, 'fast');
  const url = h.get('fl-fast-url'), system = h.get('fl-fast-system'), nor = h.get('fl-fast-nor');
  h.get('fl-fast-store').click();
  h.chooseImage({url:'https://images.example/download/archive.tar.gz',norFirmware:true});
  assert.deepEqual([system.checked,nor.checked],[false,true]);
  system.checked = true; system.emit('change'); url.emit('change');
  assert.deepEqual([system.checked,nor.checked],[true,true]);
  url.value = 'https://images.example/download/os.zip'; url.emit('input');
  assert.deepEqual([system.checked,nor.checked],[true,false]);
  assert.equal(h.get('fl-fast-url'),url);
  assert.equal(h.requests.some(request=>request.payload),false);
});

test('pasted Debian firmware URL defaults to NOR and leaves manually selected media editable', async () => {
  const h = harness();
  await openWithoutUSB(h, 'fast');
  const url = h.get('fl-fast-url'), system = h.get('fl-fast-system'), nor = h.get('fl-fast-nor');
  url.value = 'https://repo.example/Debian-13-Firmware-K3-v1.0rc3-202611270220.tar.gz';
  url.emit('input');
  assert.deepEqual([system.checked,nor.checked],[false,true]);
  system.checked = true;
  system.emit('change');
  url.emit('change');
  assert.deepEqual([system.checked,nor.checked],[true,true]);
  url.value = 'https://repo.example/Debian-13-GNOME-K3-v1.0rc3.tar.gz';
  url.emit('change');
  assert.deepEqual([system.checked,nor.checked],[true,false]);
});

test('K1 firmware packages explain the unsupported NOR partition workflow before submitting a preview', async () => {
  const h = harness();
  const firmware = {id:'k1-fw', name:'Debian-Firmware-K1.tar.gz', size:200};
  h.api.open(board);
  h.take('/api/flash-capabilities').resolve({...capabilities, chip:'k1', artifacts:[firmware],
    preparable:true, loader_sources:['builtin'], nor_workspace_supported:false});
  await drain(); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.get('fl-artifact').value = firmware.id; h.get('fl-artifact').emit('change');
  h.get('fl-mode').value = 'partitions'; h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-plan').disabled, true);
  assert.equal(h.get('fl-storage-limit').hidden, false);
  assert.match(h.get('fl-firmware-only-note').textContent, /不支持读取 NOR/);
  h.get('fl-plan').click();
  assert.equal(h.requests.some(request => request.url === '/api/flash-plan'), false);
  h.get('fl-mode').value = 'full'; h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-plan').disabled, false);
  h.get('fl-store').click();
  h.chooseImage({id:'k1-opensbi',name:'opensbi.itb',size:256});
  assert.equal(h.get('fl-mode').value, 'partitions');
  assert.equal(h.get('fl-plan').disabled, true);
  assert.equal(h.get('fl-firmware-only-note').hidden, false);
});

const controlledBoard = {...board, connection_id:'uart-generation-1'};
const scopedUSB = {stream_flash_extended:true,eeprom_identity_supported:true,target_id:'confirmed-usb', target_generation:'usb-generation-2', serial:board.serial, present:true};
const otherUSB = {target_id:'unrelated-usb', target_generation:'usb-generation-1', serial:'OTHER-SN', present:true};
const usbCapabilities = {...capabilities, stream_flash_supported:true, ram_boot_supported:true,
  nor_workspace_supported:true, storage_inventory_supported:true};

const streamBootrom = {...nativeBootromTarget, target_id:'a'.repeat(24), target_generation:'b'.repeat(24),
  chip:'k3', stream_flash_extended:true};
const streamLoader = {...streamBootrom, target_generation:'c'.repeat(24), mode:'loader'};
const streamBootromCaps = {...usbCapabilities, ...streamBootrom, board_serial:streamBootrom.serial,
  binding_revision:1, stream_prepare_only:true, reset_after_supported:true};
const streamPreparationId = 'd'.repeat(24);

async function openStreamBootrom(h) {
  h.api.open(streamBootrom, null, false, 'fast');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:streamBootrom, capabilities:streamBootromCaps}); await drain();
  const url = h.get('fl-fast-url');
  url.value = 'https://images.example/system-and-firmware.tar.gz'; url.emit('input');
  h.get('fl-fast-nor').checked = true; h.get('fl-fast-nor').emit('change');
  h.get('fl-fast-verify-archive').checked = true; h.get('fl-fast-verify-archive').emit('change');
  h.get('fl-reset-after').checked = false; h.get('fl-reset-after').emit('change');
}

function streamPreparation(request, changes = {}) {
  const draft = request.payload;
  return {id:streamPreparationId, kind:'flash-preview', actor:'web', request_id:draft.request_id, state:'completed',
    updated:Date.now()/1000, board_targets:[streamBootrom.serial],
    flash_targets:[{target_id:streamBootrom.target_id,generation:streamBootrom.target_generation}],
    flash:{operation:'stream-prepare', bootrom_preview:true, target_id:streamBootrom.target_id,
      request_serial:streamBootrom.serial, target_generation:streamBootrom.target_generation,
      prepared_target_generation:streamLoader.target_generation, binding_revision:streamBootromCaps.binding_revision,
      write_result:'not-started'},
    result:{ok:true, write_result:'not-started', stream_preparation:{
      target_id:streamBootrom.target_id, target_generation:streamLoader.target_generation, serial:streamBootrom.serial,
      binding_revision:streamBootromCaps.binding_revision, source_url:draft.url, source_sha256:draft.sha256 || '',
      system_storage:draft.system_storage, media:draft.media, verify_archive:draft.verify_archive,
      reset_after:draft.reset_after, memory_budget:1 << 30,
    }}, ...changes};
}

test('BootROM URL flash prepares without writing, then confirms the recorded options on the new generation', async () => {
  const h = harness(new Map()); await openStreamBootrom(h);
  const start = h.get('fl-fast-start');
  assert.equal(start.textContent,'准备刷机环境');
  assert.equal(start.disabled,false);
  start.click(); start.click();
  const request = h.take('/api/flash-stream');
  assert.equal(request.payload.prepare_only,true);
  assert.equal(request.payload.target_id,streamBootrom.target_id);
  assert.equal(request.payload.target_generation,streamBootrom.target_generation);
  assert.equal(request.payload.serial,streamBootrom.serial);
  assert.equal(request.payload.binding_revision,streamBootromCaps.binding_revision);
  assert.equal(request.payload.url,h.get('fl-fast-url').value);
  assert.equal(request.payload.system_storage,'auto');
  assert.deepEqual(request.payload.media,['system','nor']);
  assert.equal(request.payload.verify_archive,true);
  assert.equal(request.payload.reset_after,false);
  assert.equal(request.payload.prepared_stream_from,undefined);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'),false);

  const ready = streamPreparation(request);
  request.resolve({task:ready},202); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream' || entry.url === '/api/task-start'),false);
  assert.match(h.get('fl-board').textContent, /loader/);
  assert.doesNotMatch(h.get('fl-usb-hint').textContent, /BootROM/);
  assert.equal(h.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.get('fl-reenter-dialog').open,false);
  assert.equal(h.get('fl-fast-url').disabled,true);
  assert.equal(h.get('fl-fast-storage').disabled,true);
  assert.equal(h.get('fl-reset-after').disabled,true);
  h.get('fl-fast-start').click(); h.get('fl-fast-start').click();
  const confirmed = h.take('/api/flash-stream');
  assert.equal(confirmed.payload.prepared_stream_from,ready.id);
  assert.notEqual(confirmed.payload.prepare_only,true);
  assert.notEqual(confirmed.payload.request_id,request.payload.request_id);
  const sealed = ready.result.stream_preparation;
  for (const field of ['target_id','target_generation','serial','system_storage','verify_archive','reset_after','memory_budget'])
    assert.equal(confirmed.payload[field],sealed[field],field);
  assert.equal(confirmed.payload.url,sealed.source_url);
  assert.equal(confirmed.payload.sha256 || '',sealed.source_sha256);
  assert.deepEqual(confirmed.payload.media,sealed.media);
  assert.equal(h.get('fl-reenter-dialog').open,false);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'),false,'no duplicate confirmation');
});

test('an uncertain prepared URL dispatch queries the exact loader generation and never resubmits', async () => {
  const storage = new Map(), h = harness(storage); await openStreamBootrom(h);
  h.get('fl-fast-start').click();
  const preparation = h.take('/api/flash-stream'), ready = streamPreparation(preparation);
  preparation.resolve({task:ready},202); await drain();
  h.get('fl-fast-start').click();
  const dispatch = h.take('/api/flash-stream');
  dispatch.resolve({error:'receipt unavailable'},503); await drain();
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.equal(storage.get('decklab-flash-task:' + streamLoader.target_id), 'write/' + dispatch.payload.request_id);
  h.get('fl-recover').click(); const readback = h.take('/api/task?request_id=');
  const query = new URL(readback.url,'https://example.test').searchParams;
  assert.equal(query.get('request_id'), dispatch.payload.request_id);
  assert.equal(query.get('target_generation'), streamLoader.target_generation);
  assert.equal(readback.payload, undefined);
  readback.resolve({task:{id:'original-url-write', kind:'flash', state:'running', request_id:dispatch.payload.request_id,
    flash:{operation:'stream'}, progress:{phase:'writing', done:64, total:128}}});
  await drain();
  assert.match(h.get('fl-task-id').textContent,/original-url-write/);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'),false);
});

test('a mismatched BootROM URL receipt cannot enable write confirmation on another generation', async () => {
  const h = harness(new Map()); await openStreamBootrom(h);
  h.get('fl-fast-start').click();
  const request = h.take('/api/flash-stream'), ready = streamPreparation(request);
  ready.flash.prepared_target_generation = 'e'.repeat(24);
  request.resolve({task:ready},202); await drain();
  const start = h.get('fl-fast-start');
  assert.ok(start.textContent !== '确认覆盖并刷写' || start.disabled || start.hidden);
  if (!start.disabled && !start.hidden) start.click();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream' && entry.payload.prepare_only !== true),false);
});

test('an incomplete BootROM URL receipt cannot confirm a write with default or invalid options', async () => {
  const invalidOptions = [
    {system_storage:undefined}, {media:['system','unknown']}, {media:['system','system']},
    {source_sha256:undefined}, {reset_after:undefined}, {verify_archive:undefined},
    {memory_budget:undefined}, {binding_revision:undefined},
  ];
  for (const options of invalidOptions) {
    const h = harness(new Map()); await openStreamBootrom(h);
    h.get('fl-fast-start').click();
    const request = h.take('/api/flash-stream'), ready = streamPreparation(request);
    Object.assign(ready.result.stream_preparation, options);
    request.resolve({task:ready},202); await drain();
    const start = h.get('fl-fast-start');
    assert.equal(start.textContent === '确认覆盖并刷写' && !start.disabled && !start.hidden, false, Object.keys(options)[0]);
    if (!start.disabled && !start.hidden) start.click();
    assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream' && entry.payload.prepare_only !== true), false);
  }
});

test('refresh restores the original BootROM URL preparation only on its recorded USB generation', async () => {
  const storage = new Map(), h = harness(storage); await openStreamBootrom(h);
  h.get('fl-fast-manual-disks').click();
  const selectedDisk = h.get('fl-fast-storage');
  selectedDisk.value = 'usb:2'; selectedDisk.emit('change');
  h.get('fl-fast-start').click();
  const request = h.take('/api/flash-stream'), ready = streamPreparation(request);
  assert.equal(request.payload.system_storage, 'usb:2');
  request.resolve({task:ready},202); await drain();
  const reopened = harness(new Map(storage));
  reopened.api.open(streamLoader, null, false, 'fast');
  const lookup = reopened.take('/api/task?request_id=');
  assert.equal(new URL(lookup.url,'http://test').searchParams.get('request_id'),request.payload.request_id);
  lookup.resolve({task:ready}); await drain();
  assert.equal(reopened.get('fl-fast-url').value,ready.result.stream_preparation.source_url);
  assert.equal(reopened.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(reopened.get('fl-fast-start').disabled,false);
  const reopenedDisk = reopened.get('fl-fast-storage');
  assert.equal(reopenedDisk.parentElement.tagName, 'label');
  assert.equal(reopenedDisk.value, 'usb:2');
  assert.ok(reopenedDisk.children.some(option => option.value === 'usb:2'));
  assert.equal(reopenedDisk.disabled, true);
  reopenedDisk.value = 'auto'; reopenedDisk.emit('change');
  assert.equal(reopenedDisk.value, 'usb:2');
  assert.equal(reopened.requests.some(entry => entry.url === '/api/flash-stream'),false);
  reopened.get('fl-fast-start').click();
  assert.equal(reopened.take('/api/flash-stream').payload.system_storage, 'usb:2');

  const history = harness();
  history.api.open(streamLoader, ready, false, 'fast'); await drain();
  if (history.requests.some(entry => entry.url.startsWith('/api/flash-capabilities?'))) {
    history.take('/api/flash-capabilities?').resolve({...streamBootromCaps, ...streamLoader, stream_prepare_only:false});
    await drain();
  }
  assert.equal(history.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(history.get('fl-fast-start').disabled,false);
  assert.equal(history.get('fl-reset-after').checked,ready.result.stream_preparation.reset_after);
  assert.equal(history.get('fl-reset-after').disabled,true);
  assert.equal(history.requests.some(entry => entry.url === '/api/flash-stream'),false);

  const replaced = harness(new Map(storage));
  replaced.api.open({...streamLoader,target_generation:'e'.repeat(24)}, ready, false, 'fast'); await drain();
  const start = replaced.get('fl-fast-start');
  assert.ok(start.disabled || start.hidden);
  start.click();
  assert.equal(replaced.requests.some(entry => entry.url === '/api/flash-stream'),false);
});

async function openWithoutUSB(h, operation, initialCapabilities = capabilities, page = controlledBoard) {
  h.api.open(page, null, false, operation);
  h.take('/api/flash-capabilities').resolve({...initialCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'revision-1'}}); await drain();
  assert.equal(h.get('fl-target-picker').hidden, true);
  assert.equal(h.requests.some(r => r.url === '/api/flash-target' || r.payload), false);
}

test('K1 inventory loader limits URL writes to the active disk while preserving archive checks', async () => {
  const h = harness(), target = {...scopedUSB,chip:'k1'};
  h.api.open(target,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const caps = {...usbCapabilities,chip:'k1',stream_active_only:true,stream_flash_extended:true};
  h.take('/api/flash-target').resolve({target,capabilities:caps}); await drain();
  assert.equal(h.get('fl-fast-nor-field').hidden,true);
  assert.equal(h.get('fl-fast-checksum-field').hidden,false);
  assert.equal(h.get('fl-fast-system-label').textContent,'系统盘');
  assert.equal(h.get('fl-fast-manual-disks').hidden,true);
  assert.match(h.get('fl-fast-media-hint').textContent,/活动系统盘/);
  h.get('fl-fast-store').click();
  assert.equal(h.imagePicker().streamFirmware,false);
  assert.equal(h.imagePicker().streamURL('https://images.example.test/os.zip'),true);
  const url = h.get('fl-fast-url');
  url.value = 'https://images.example.test/Debian-13-Firmware-K1-v1.tar.gz'; url.emit('change');
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.match(h.get('fl-fast-media-hint').textContent,/普通刷机/);
  url.value = 'https://images.example.test/os.tar.gz'; url.emit('change');
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-stream'),false);
});

test('baseline helper streams system TAR and rejects unsupported selections', async () => {
  const h = harness(), target = {...scopedUSB,chip:'k1',stream_flash_extended:false,eeprom_identity_supported:false};
  h.api.open(target,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const legacy = {...usbCapabilities,chip:'k1',stream_flash_extended:false,eeprom_identity_supported:false};
  h.take('/api/flash-target').resolve({target,capabilities:legacy}); await drain();
  const start = h.get('fl-fast-start'), url = h.get('fl-fast-url');
  assert.equal(h.get('fl-fast-nor-field').hidden,true);
  assert.equal(h.get('fl-fast-checksum-field').hidden,true);
  assert.equal(h.get('fl-fast-manual-disks').hidden,true);
  h.get('fl-fast-store').click();
  assert.equal(h.imagePicker().streamFirmware,false);
  assert.equal(h.imagePicker().streamURL('https://images.example/a.zip'),false);
  assert.throws(() => h.chooseImage({url:'https://images.example/os.tar',norFirmware:true}),/镜像包/);
  url.value = 'https://images.example/os.zip'; url.emit('change'); start.click();
  assert.equal(start.disabled,true);
  assert.match(h.get('fl-fast-media-hint').textContent,/仅支持从 TAR/);
  url.value = 'https://images.example/Debian-13-Firmware-K1-v1.tar'; url.emit('change'); start.click();
  assert.equal(start.disabled,true);
  assert.equal(h.get('fl-fast-system').checked,true);
  assert.equal(h.get('fl-fast-nor-field').hidden,true);
  url.value = 'https://images.example/os.tgz'; url.emit('change');
  const verify = h.get('fl-fast-verify-archive'); verify.checked = true; verify.emit('change');
  assert.equal(start.disabled,false); assert.equal(h.get('fl-fast-checksum-field').hidden,true);
  const disk = h.get('fl-fast-storage'); disk.value = 'usb:0'; disk.emit('change');
  assert.equal(disk.value,'auto');
  assert.equal(start.disabled,false);
  assert.equal(h.requests.length,0);
  start.click();
  const stream = h.take('/api/flash-stream');
  assert.equal(stream.payload.url,url.value); assert.equal(stream.payload.system_storage,'auto');
  assert.deepEqual(stream.payload.media,['system']); assert.equal(stream.payload.verify_archive,false);
});

test('fast flash submits only the last URL and media entered in the draft', async () => {
  const h = harness();
  h.api.open(scopedUSB,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:scopedUSB,capabilities:usbCapabilities}); await drain();
  const url = h.get('fl-fast-url'), nor = h.get('fl-fast-nor'), digest = h.get('fl-fast-verify-archive');
  const selected = 'https://images.example/selected.tar.gz';
  url.value = selected; url.emit('input');
  digest.checked = true; digest.emit('change');
  assert.equal(h.get('fl-fast-start').disabled,false);
  url.value = 'https://images.example/other.tar.gz'; nor.checked = true; digest.checked = false;
  h.get('fl-fast-start').click();
  const request = h.take('/api/flash-stream');
  assert.equal(request.payload.url,selected);
  assert.deepEqual(request.payload.media,['system']);
  assert.equal(request.payload.verify_archive,true);
});

test('unadvertised EEPROM actions stay disabled while a baseline K3 can select its USB disk', async () => {
  const legacy = {...usbCapabilities,chip:'k3',stream_flash_extended:false,eeprom_identity_supported:false};
  const h = harness(), target = {...scopedUSB,chip:'k3',usb:{port_path:[1,2]}};
  h.api.open(target); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:legacy}); await drain();
  assert.equal(h.get('fl-identity').hidden,true); h.get('fl-identity-read').emit('click');
  assert.equal(h.requests.length,0);
  h.api.open(target,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:legacy}); await drain();
  h.get('fl-fast-manual-disks').click(); const disk = h.get('fl-fast-storage');
  assert.ok(disk.children.at(-1).children.some(item => item.value === 'usb:3'));
  disk.value = 'usb:3'; disk.emit('change');
  const url = h.get('fl-fast-url'); url.value = 'https://images.example/os.tar.gz'; url.emit('input');
  h.get('fl-fast-start').click(); assert.equal(h.take('/api/flash-stream').payload.system_storage,'usb:3');
});

async function confirmDownload(h, button, detectedCapabilities = usbCapabilities, target = scopedUSB) {
  h.get(button).click();
  h.get(button).click();
  h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'revision-2'}}); await drain();
  if (button === 'fl-prepare-board') {
    assert.ok(!h.get('fl-reenter-dialog').open);
  } else {
    assert.equal(h.get('fl-reenter-dialog').open,true);
    assert.match(h.get('fl-reenter-board').textContent, new RegExp(board.serial));
    assert.match(h.get('fl-reenter-description').textContent,/重启此板/);
    assert.equal(h.requests.some(r=>['/api/task-start','/api/flash-plan','/api/flash-stream'].includes(r.url)),false);
    h.get('fl-reenter-submit').click(); h.get('fl-reenter-submit').click(); await drain();
  }
  const control = h.take('/api/task-start');
  assert.equal(control.payload.kind,'hardware-enter-download');
  assert.equal(control.payload.serial,board.serial);
  assert.equal(control.payload.connection_id,controlledBoard.connection_id);
  assert.equal(control.payload.wiring_revision,'revision-2');
  assert.ok(control.payload.request_id);
  control.resolve({task:{id:'original-control',state:'completed'}}); await drain();
  h.take('/api/flash-discover').resolve({targets:[otherUSB,target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_id,target.target_id);
  probe.resolve({target,capabilities:detectedCapabilities}); await drain();
}

const controlledDownloadCapabilities = {...capabilities,controlled_download_supported:true,board_serial:controlledBoard.serial};
const verifiedDownloadCapabilities = {...usbCapabilities,...scopedUSB, board_serial:controlledBoard.serial};
function controlledDownloadTask(request, options = {}) {
  return {id:'native-download-task', kind:'hardware-enter-download', actor:'web', request_id:request,
    state:'completed', progress:{phase:'board-usb-identity-verified'},
    targets:[{serial:controlledBoard.serial,connection_id:controlledBoard.connection_id}],
    result:{flash_target:{target_id:scopedUSB.target_id,target_generation:scopedUSB.target_generation,serial:controlledBoard.serial}},
    ...options};
}
async function askControlledDownload(h, button = 'fl-prepare-board') {
  h.get(button).click();
  h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'native-wiring'}}); await drain();
  assert.equal(h.get('fl-reenter-dialog').open,true);
  assert.equal(h.requests.some(entry => ['/api/task-start','/api/flash-target'].includes(entry.url)),false);
}
async function startControlledDownload(h, button) {
  await askControlledDownload(h, button);
  h.get('fl-reenter-submit').click(); h.get('fl-reenter-submit').click(); await drain();
  const request = h.take('/api/task-start');
  assert.equal(request.payload.resolve_flash_target,true);
  assert.equal(request.payload.kind,'hardware-enter-download');
  assert.equal(request.payload.serial,controlledBoard.serial);
  assert.equal(request.payload.connection_id,controlledBoard.connection_id);
  assert.equal(request.payload.wiring_revision,'native-wiring');
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
  return request;
}
async function adoptControlledDownload(h, capabilities = verifiedDownloadCapabilities) {
  const lookup = h.take('/api/flash-capabilities?target_id=');
  const parameters = new URL(lookup.url,'http://test').searchParams;
  assert.equal(parameters.get('target_id'),scopedUSB.target_id);
  assert.equal(parameters.get('target_generation'),scopedUSB.target_generation);
  assert.equal(parameters.get('serial'),controlledBoard.serial);
  lookup.resolve(capabilities); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.requests.some(entry => ['/api/flash-discover','/api/flash-target'].includes(entry.url)),false);
}

test('serial controller download pins its own revision and rejects missing or conflicting drivers', async () => {
  const driver = {id:'ascii-board', revision:'d'.repeat(64), actions:[{id:'enter-download'}]};
  for (const serial_drivers of [[driver], [], [driver, driver], [{...driver,revision:''}]]) {
    const h = harness(new Map());
    await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
    h.get('fl-prepare-board').click();
    h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
    h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'unrelated-slot'},
      providers:{'enter-download':'serial-driver'},serial_drivers}); await drain();
    if (serial_drivers.length === 1 && serial_drivers[0] === driver) {
      assert.equal(h.get('fl-reenter-dialog').open, true);
      h.get('fl-reenter-submit').click(); await drain();
      const request = h.take('/api/task-start');
      assert.equal(request.payload.wiring_revision, driver.revision);
      request.resolve({task:controlledDownloadTask(request.payload.request_id)}); await drain();
      await adoptControlledDownload(h);
    } else {
      assert.equal(h.get('fl-reenter-dialog').open, false);
    }
    assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
  }
});

test('native Enter Download requires explicit consent from the board page', async () => {
  const h = harness(new Map());
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  await askControlledDownload(h);
  h.get('fl-reenter-cancel').click(); await drain();
  assert.equal(h.get('fl-prepare-board').disabled,false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
  const request = await startControlledDownload(h);
  request.resolve({task:controlledDownloadTask(request.payload.request_id)}); await drain();
  await adoptControlledDownload(h);
  assert.match(h.get('fl-status').textContent,/已进入下载模式/);
});

test('administrator can explicitly recover a board reservation before retrying Enter Download', async () => {
  const h = harness(new Map(), {isOwner: () => true});
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  const denied = await startControlledDownload(h);
  denied.resolve({error:'execution lease requires recovery'}, 423);
  await drain();
  h.take('/api/input-owner?').resolve({input_owner:{scope:'board', serial:controlledBoard.serial,
    actor:'shared-agent/example', state:'recovery', generation:24}});
  await drain();
  assert.match(h.get('fl-reenter-dialog').textContent, /接管板卡执行占用[\s\S]*shared-agent\/example/);
  assert.equal(h.requests.some(entry => entry.url === '/api/input-release'), false);
  h.get('fl-reenter-submit').click();
  await drain();
  const release = h.take('/api/input-release');
  assert.equal(release.payload.expected_generation, 24);
  assert.equal(release.payload.process_stopped_confirmed, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
  release.resolve({ok:true,input_owner:null});
  await drain();
  const retry = h.take('/api/task-start');
  assert.notEqual(retry.payload.request_id, denied.payload.request_id);
  retry.resolve({task:controlledDownloadTask(retry.payload.request_id)});
  await drain();
  await adoptControlledDownload(h);
});

test('administrator takes the console over before retrying Enter Download', async () => {
  const h = harness(new Map(), {isOwner: () => true, clientId: 'browser-console-1'});
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  const denied = await startControlledDownload(h);
  denied.resolve({error:'board input is owned by another client'}, 423);
  await drain();
  const owner = h.take('/api/input-owner?');
  assert.match(owner.url, /scope=serial/);
  owner.resolve({input_owner:{id:'console-owner-1',
    actor:'shared-agent/example', client_id:'', connection_id:controlledBoard.connection_id}});
  await drain();
  assert.match(h.get('fl-reenter-dialog').textContent, /接管串口输入[\s\S]*shared-agent\/example/);
  // Taking the console is not a board-lease recovery.
  assert.equal(h.requests.some(entry => entry.url === '/api/input-release'), false);
  h.get('fl-reenter-submit').click();
  await drain();
  const claim = h.take('/api/input-claim');
  assert.equal(claim.payload.takeover, true);
  assert.equal(claim.payload.expected_owner, 'console-owner-1');
  assert.equal(claim.payload.client_id, 'browser-console-1');
  assert.equal(claim.payload.serial, controlledBoard.serial);
  claim.resolve({ok:true,input_owner:{actor:'web',client_id:'browser-console-1'}});
  await drain();
  const retry = h.take('/api/task-start');
  assert.notEqual(retry.payload.request_id, denied.payload.request_id);
  retry.resolve({task:controlledDownloadTask(retry.payload.request_id)});
  await drain();
  await adoptControlledDownload(h);
});

const pendingInventoryLoader = {...scopedUSB, target_generation:'inventory-loader', mode:'loader', chip:'k3',
  supported:false, reason:'task prepared this loader; detect again after the task finishes'};

for (const chip of ['k1', 'k3']) {
  test(chip + ' uses the same no-write URL preparation after a controlled download into BootROM', async () => {
    const h = harness(new Map());
    await openWithoutUSB(h, 'fast', controlledDownloadCapabilities);
    const url = h.get('fl-fast-url');
    url.value = 'https://images.example.test/system.tar.gz'; url.emit('input');
    const control = await startControlledDownload(h, 'fl-fast-start');
    control.resolve({task:controlledDownloadTask(control.payload.request_id)}); await drain();
    await adoptControlledDownload(h, {...verifiedDownloadCapabilities, chip, mode:'bootrom', preparable:true,
      stream_prepare_only:true, stream_active_only:chip === 'k1', storage_inventory_preferred:chip === 'k3',
      storage_inventory_scope:chip === 'k1' ? 'physical' : undefined});
    const prep = h.take('/api/flash-stream');
    assert.equal(prep.payload.prepare_only, true);
    assert.equal(prep.payload.serial, controlledBoard.serial);
    assert.equal(prep.payload.target_generation, scopedUSB.target_generation);
    assert.equal(prep.payload.url, url.value);
    assert.deepEqual(prep.payload.media, ['system']);
    assert.ok(!h.requests.some(r => r.url === '/api/flash-stream' || r.url === '/api/task-start'));
  });
}

test('native controlled URL flash reviews the disk before writing to the confirmed USB target', async () => {
  let now = 0;
  const h = harness(new Map(), {}, () => now);
  await openWithoutUSB(h,'fast',controlledDownloadCapabilities);
  h.get('fl-fast-url').value = 'https://images.example/os.tar.gz'; h.get('fl-fast-url').emit('input');
  const request = await startControlledDownload(h,'fl-fast-start');
  const checking = controlledDownloadTask(request.payload.request_id,{state:'running',progress:{phase:'checking-usb-identity'},result:{}});
  request.resolve({task:checking}); await drain();
  now += 12000;
  h.take('/api/task?id=').resolve({task:checking}); await drain();
  assert.match(h.get('fl-status').textContent,/等待新 USB 连接.*已用 12 秒/);
  const poll = [...h.timers.values()].pop();
  h.timers.clear(); poll();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream' || entry.url === '/api/flash-discover'),false);
  h.take('/api/task?id=').resolve({task:controlledDownloadTask(request.payload.request_id)}); await drain();
  await adoptControlledDownload(h);
  const read = h.take('/api/task-start');
  assert.equal(read.payload.target_generation,scopedUSB.target_generation);
  assert.equal(read.payload.inventory_only,true);
  assert.equal(read.payload.include_versions,undefined);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'),false);
  const loader = pendingInventoryLoader;
  const ready = {id:'native-url-inventory',kind:'flash',state:'completed',request_id:read.payload.request_id,
    flash_targets:[scopedUSB],board_targets:[controlledBoard.serial],
    result:{target_generation:loader.target_generation},flash:{operation:'storage-inventory',storage_inventory:{
      storages:[{id:'nvme:0',size:200,capacity_verified:true}]}}};
  read.resolve({task:ready}); await drain();
  assert.match(h.get('fl-status').textContent,/已读取磁盘列表.*核对/);
  assert.equal(h.get('fl-task-status').textContent,'');
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[loader]}); await drain();
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'),false);
  h.take('/api/tasks').resolve({tasks:[ready]}); await drain();
  assert.match(h.get('fl-status').textContent,/正在重新核对临时加载器/);
  h.get('fl-fast-read-disks').click(); h.get('fl-fast-start').click(); h.api.refreshUSB();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation,loader.target_generation);
  assert.equal(probe.payload.serial,controlledBoard.serial);
  assert.equal(h.requests.length,0);
  probe.resolve({target:{...loader,supported:true,reason:''},capabilities:{...verifiedDownloadCapabilities,
    target_generation:loader.target_generation}}); await drain();
  assert.equal(h.get('fl-fast-storage').value,'nvme:0');
  assert.equal(h.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.get('fl-status').textContent,'');
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'),false);
  h.get('fl-fast-start').click();
  const stream = h.take('/api/flash-stream');
  assert.equal(stream.payload.target_id,scopedUSB.target_id);
  assert.equal(stream.payload.target_generation,loader.target_generation);
  assert.equal(stream.payload.system_storage,'nvme:0');
  assert.equal(stream.payload.serial,controlledBoard.serial);
});

test('a restored inventory waits for the original task and checks the loader only after completion', async () => {
  let now = 0;
  const h = harness(new Map(), {}, () => now);
  const target = {...pendingInventoryLoader, reason:'verifying the prepared USB loader'};
  const reading = {id:'original-disk-read',kind:'flash',state:'running',progress:{phase:'preparing-loader'},
    flash:{operation:'storage-inventory',write_result:'not-started',target_id:target.target_id}};
  h.api.open(target,null,false,'fast');
  h.take('/api/tasks').resolve({tasks:[reading]}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-capabilities?').resolve({...target,stream_flash_supported:false}); await drain();
  const poll = () => { const next = [...h.timers.values()].pop(); h.timers.clear(); next(); };
  now += 9000; poll();
  h.take('/api/task?id=original-disk-read').resolve({task:reading}); await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.match(h.get('fl-progress-text').textContent,/加载临时刷机器.*已用 9 秒/);
  assert.equal(h.requests.length,0);
  const ready = {...reading,state:'completed',result:{target_generation:target.target_generation},
    flash:{...reading.flash,storage_inventory:{storages:[{id:'nvme:0',size:200,capacity_verified:true}]}}};
  poll();
  h.take('/api/task?id=original-disk-read').resolve({task:ready}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[ready]}); await drain();
  const probe = h.take('/api/flash-target');
  probe.resolve({target,capabilities:{...target,stream_flash_supported:false}}); await drain();
  assert.match(h.get('fl-status').textContent,/正在核对临时加载器.*请稍候.*重新检测 USB/);
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.equal(h.requests.length,0);
  assert.deepEqual(h.paths.filter(path => path === '/api/flash-target' || path === '/api/task-start' || path === '/api/flash-stream'),
    ['/api/flash-target']);
});

test('loader recovery respects a hold, an unsupported device, and changes of board or USB generation', async () => {
  for (const state of ['hold','unsupported','serial','paired-only','generation']) {
    const h = harness(), target = {...pendingInventoryLoader};
    if (state === 'unsupported') target.reason = 'live-layout-invalid';
    const held = {id:'recovery',kind:'flash',state:'completed',result:{target_generation:target.target_generation},
      flash:{operation:'storage-inventory',storage_inventory:{storages:[]},recovery_required:true}};
    h.api.open(target,null,false,'fast');
    h.take('/api/tasks').resolve({tasks:state === 'hold' ? [held] : []}); await drain();
    if (state === 'hold') h.take('/api/flash-events').resolve({events:[]});
    if (state === 'unsupported' || state === 'hold') {
      h.take('/api/flash-capabilities?').resolve(target); await drain();
      assert.equal(h.paths.includes('/api/flash-target'),false);
      if (state === 'hold') assert.equal(h.get('fl-recovery-field').hidden,false);
      else assert.match(h.get('fl-status').textContent,/存储布局校验失败/);
    } else {
      const changed = state === 'paired-only' ? {...target,serial:'',console_link:{state:'linked',serial:target.serial}}
        : state === 'serial' ? {...target,serial:'OTHER-SN'} : {...target,target_generation:'another-generation'};
      h.take('/api/flash-target').resolve({target:changed,capabilities:usbCapabilities}); await drain();
      assert.match(h.get('fl-status').textContent,/身份已变化|连接已变化/);
    }
    assert.equal(h.get('fl-fast-start').disabled,true);
    assert.equal(h.requests.length,0);
  }
});

const usb2Loader = {...scopedUSB, chip:'k3', mode:'loader', usb_link_speed:3};
const usb2SSD = {id:'nvme:0',size:500000000000,capacity_verified:true};
const usb2Other = {id:'scsi:0',size:128000000000,capacity_verified:true};

async function openSpeedChoice(h, selected = '') {
  h.api.open({...controlledBoard}, null, false, 'fast');
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[usb2Loader]}); await drain();
  const read = {id:'usb2-disks', kind:'flash', state:'completed', result:{target_generation:usb2Loader.target_generation},
    flash:{operation:'storage-inventory', target_id:usb2Loader.target_id, storage_inventory:{storages:[usb2Other, usb2SSD]}}};
  h.take('/api/tasks').resolve({tasks:selected ? [read] : []}); await drain();
  h.take('/api/flash-target').resolve({target:usb2Loader, capabilities:{...usbCapabilities,
    ...usb2Loader, board_serial:usb2Loader.serial, stream_prefer_usb3:true, reset_after_supported:true}}); await drain();
  const url = h.get('fl-fast-url');
  url.value = 'https://images.example/os.tar.gz'; url.emit('input');
  if (selected) {
    const select = h.get('fl-fast-storage');
    select.value = selected; select.emit('change');
    h.get('fl-fast-verify-archive').checked = true; h.get('fl-fast-verify-archive').emit('change');
  }
  h.get('fl-fast-start').click();
  assert.equal(h.get('fl-reenter-dialog').open, true);
  assert.match(h.get('fl-reenter-dialog').textContent, /USB 速率/);
}

async function confirmUSB3(h, caps = streamBootromCaps) {
  h.get('fl-reenter-submit').click(); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'native-wiring'}}); await drain();
  const control = h.take('/api/task-start');
  assert.equal(control.payload.resolve_flash_target, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'), false);
  control.resolve({task:controlledDownloadTask(control.payload.request_id,{result:{flash_target:streamBootrom}})});
  await drain();
  h.take('/api/flash-capabilities?target_id=').resolve(caps); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
}

test('URL flash can keep USB 2.0 or prepare a new USB connection before writing', async () => {
  for (const tryUSB3 of [false, true]) {
    const h = harness(new Map());
    await openSpeedChoice(h);
    if (tryUSB3) await confirmUSB3(h);
    else {
      const choice = h.get('fl-builtin-layout-choice');
      choice.value = 'usb2'; choice.emit('change');
      h.get('fl-reenter-submit').click(); await drain();
    }
    const stream = h.take('/api/flash-stream');
    assert.equal(stream.payload.target_generation, tryUSB3 ? streamBootrom.target_generation : usb2Loader.target_generation);
    assert.equal(stream.payload.prepare_only, tryUSB3 ? true : undefined);
    assert.equal(stream.payload.system_storage, 'auto');
  }
});

async function readAfterSpeedChange(h, storages) {
  await openSpeedChoice(h, usb2SSD.id);
  await confirmUSB3(h);
  assert.doesNotMatch(h.get('fl-status').textContent, /目标磁盘选项已变化/);
  const read = h.take('/api/task-start');
  assert.equal(read.payload.inventory_only,true);
  assert.equal(read.payload.target_id,streamBootrom.target_id);
  assert.equal(read.payload.target_generation,streamBootrom.target_generation);
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.match(h.get('fl-fast-storage').textContent,/nvme:0 · 待核对/);
  const ready = {id:'usb3-disks', kind:'flash', state:'completed', request_id:read.payload.request_id,
    result:{target_generation:streamLoader.target_generation},
    flash:{operation:'storage-inventory', target_id:streamLoader.target_id, storage_inventory:{storages}}};
  read.resolve({task:ready}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  const loader = {...streamLoader, supported:true, usb_link_speed:4};
  h.take('/api/flash-discover').resolve({targets:[loader]}); await drain();
  h.take('/api/tasks').resolve({tasks:[ready]}); await drain();
  h.take('/api/flash-capabilities?target_id=').resolve({...usbCapabilities,...loader,reset_after_supported:true}); await drain();
  assert.equal(h.paths.includes('/api/flash-stream'),false);
  assert.equal(h.requests.length,0);
}

test('URL flash checks the selected disk again on USB 3.0 and waits for a separate write confirmation', async () => {
  const h = harness(new Map());
  await readAfterSpeedChange(h, [usb2SSD,usb2Other]);
  assert.equal(h.get('fl-fast-storage').value,usb2SSD.id);
  assert.equal(h.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(h.get('fl-fast-start').disabled,false);
  h.get('fl-fast-start').click(); h.get('fl-fast-start').click();
  const write = h.take('/api/flash-stream');
  assert.equal(write.payload.system_storage,usb2SSD.id);
  assert.equal(write.payload.target_generation,streamLoader.target_generation);
  assert.equal(write.payload.url,'https://images.example/os.tar.gz');
  assert.equal(write.payload.verify_archive,true);
  assert.equal(h.requests.length,0);
});

test('URL flash never substitutes another or unverified disk after changing USB speed', async () => {
  for (const disks of [[usb2Other], [{...usb2SSD,size:usb2SSD.size/2}], [{...usb2SSD,capacity_verified:false}], []]) {
    const h = harness(new Map());
    await readAfterSpeedChange(h, disks);
    assert.equal(h.get('fl-fast-storage').value,'');
    assert.equal(h.get('fl-fast-start').disabled,true);
    assert.match(h.get('fl-status').textContent,/重新选择/);
    h.get('fl-fast-manual-disks').click();
    assert.equal(h.get('fl-fast-storage').value,'');
    h.get('fl-fast-start').click();
    assert.equal(h.requests.length,0);
    if (disks[0]?.id === usb2Other.id) {
      const select = h.get('fl-fast-storage');
      select.value = usb2Other.id; select.emit('change');
      assert.equal(h.get('fl-fast-start').disabled,false);
      assert.doesNotMatch(h.get('fl-status').textContent,/重新选择/);
      h.get('fl-fast-start').click();
      assert.equal(h.take('/api/flash-stream').payload.system_storage,usb2Other.id);
    }
  }
});

test('URL flash stays unselected if the USB 3.0 disk check is unavailable or rejected', async () => {
  for (const supported of [true,false]) {
    const h = harness(new Map());
    await openSpeedChoice(h,usb2SSD.id);
    await confirmUSB3(h,{...streamBootromCaps,storage_inventory_supported:supported});
    if (supported) {
      const read = h.take('/api/task-start');
      assert.equal(read.payload.inventory_only,true);
      read.resolve({error:'busy'},423); await drain();
    }
    assert.equal(h.get('fl-fast-storage').value,'');
    assert.equal(h.get('fl-fast-start').disabled,true);
    h.get('fl-fast-start').click();
    assert.equal(h.requests.length,0);
    assert.equal(h.paths.includes('/api/flash-stream'),false);
  }
});

test('keeping USB 2.0 preserves an explicit disk, and cancelling the prompt does not submit anything', async () => {
  const h = harness(new Map());
  await openSpeedChoice(h,usb2SSD.id);
  h.get('fl-reenter-cancel').click(); await drain();
  assert.equal(h.requests.length,0);
  assert.equal(h.get('fl-fast-storage').value,usb2SSD.id);
  h.get('fl-fast-start').click();
  const choice = h.get('fl-builtin-layout-choice');
  choice.value = 'usb2'; choice.emit('change');
  h.get('fl-reenter-submit').click(); await drain();
  const write = h.take('/api/flash-stream');
  assert.equal(write.payload.system_storage,usb2SSD.id);
  assert.equal(write.payload.target_generation,usb2Loader.target_generation);
  assert.equal(h.requests.length,0);
});

test('a foreign disk receipt after switching USB is ignored and only the original request can be queried', async () => {
  for (const mismatched of ['request', 'target']) {
    const h = harness(new Map());
    await openSpeedChoice(h,usb2SSD.id);
    await confirmUSB3(h);
    const read = h.take('/api/task-start');
    const ready = {id:'another-inventory', kind:'flash', state:'completed',
      request_id:mismatched === 'request' ? 'earlier-inventory-request' : read.payload.request_id,
      result:{target_generation:streamLoader.target_generation},
      flash:{operation:'storage-inventory',target_id:mismatched === 'target' ? usb2Loader.target_id : streamLoader.target_id,
        storage_inventory:{storages:[usb2SSD]}}};
    read.resolve({task:ready}); await drain();
    assert.equal(h.requests.length,0);
    assert.equal(h.get('fl-fast-start').disabled,true);
    assert.equal(h.get('fl-recover').hidden,false);
    h.get('fl-recover').click();
    const query = h.take('/api/task?request_id=');
    assert.equal(new URL(query.url,'https://example.test').searchParams.get('request_id'),read.payload.request_id);
    query.resolve({task:ready}); await drain();
    assert.equal(h.requests.length,0);
    assert.equal(h.get('fl-fast-start').disabled,true);
    assert.match(h.get('fl-status').textContent,/任务响应与请求不匹配/);
    assert.equal(h.paths.filter(path => path === '/api/task-start').length,2);
    assert.equal(h.paths.includes('/api/flash-stream'),false);
  }
});

test('changing a disk while the USB speed prompt is open cancels the original action before reset', async () => {
  const h = harness(new Map());
  await openSpeedChoice(h,usb2SSD.id);
  const select = h.get('fl-fast-storage');
  select.value = usb2Other.id; select.emit('change');
  h.get('fl-reenter-submit').click(); await drain();
  assert.equal(h.requests.length,0);
  assert.equal(select.value,usb2Other.id);
});

test('an attached native URL target lists the verified disk before enabling writes', async () => {
  const h = harness();
  const target = {...scopedUSB,chip:'k3',mode:'loader'};
  h.api.open(target,null,false,'fast');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:{...usbCapabilities,storage_inventory_preferred:true}}); await drain();
  const url = h.get('fl-fast-url'); url.value='https://images.example/os.tar.gz'; url.emit('input');
  assert.equal(h.get('fl-fast-start').textContent,'准备设备并核对写入范围');
  h.get('fl-fast-start').click();
  const read = h.take('/api/task-start');
  assert.equal(read.payload.inventory_only,true);
  assert.equal(read.payload.target_generation,target.target_generation);
  assert.equal(h.requests.length,0);
});

test('refresh follows the original native download task across a lost admission response', async () => {
  for (const actor of ['web','shared-agent/0123456789abcdef']) {
    const storage = new Map(), options = {maintenanceActor:() => actor}, h = harness(storage, options);
    await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
    const request = await startControlledDownload(h);
    request.reject(new Error('lost admission response')); await drain();
    assert.equal(h.get('fl-recover').hidden,false);
    if (actor !== 'web') {
      const other = harness(storage, {maintenanceActor:() => 'shared-agent/1111111111111111'});
      await openWithoutUSB(other,'normal',controlledDownloadCapabilities);
      assert.equal(other.requests.some(entry => entry.url.startsWith('/api/task?request_id=')),false);
    }
    const refreshed = harness(storage, options);
    refreshed.api.open({...controlledBoard,connection_id:'next-uart-generation'});
    const lookup = refreshed.take('/api/task?request_id=');
    assert.equal(new URL(lookup.url,'http://test').searchParams.get('request_id'),request.payload.request_id);
    assert.equal(refreshed.requests.length,0);
    lookup.resolve({task:controlledDownloadTask(request.payload.request_id,{actor})}); await drain();
    await adoptControlledDownload(refreshed);
    assert.equal(refreshed.get('fl-recover').hidden,true);
    assert.equal(refreshed.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-plan'),false);
  }
});

test('a download-mode submission timeout keeps the original task available for review', async () => {
  const h = harness(new Map());
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  const request = await startControlledDownload(h);
  request.resolve({error:'request timeout'},408); await drain();
  assert.equal(h.get('fl-prepare-board').disabled,true);
  assert.equal(h.get('fl-recover').hidden,false);
  h.get('fl-recover').click(); await drain();
  const lookup = h.take('/api/task?request_id=');
  assert.equal(new URL(lookup.url,'http://test').searchParams.get('request_id'),request.payload.request_id);
  lookup.resolve({task:controlledDownloadTask(request.payload.request_id)}); await drain();
  await adoptControlledDownload(h);
  assert.match(h.get('fl-status').textContent,/已进入下载模式/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
});

test('a wrong control task or a stale USB receipt offers read-only recovery without another controller or probe', async () => {
  for (const mismatch of ['scope','usb']) {
    const h = harness(new Map());
    await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
    const request = await startControlledDownload(h), task = controlledDownloadTask(request.payload.request_id);
    if (mismatch === 'scope') task.targets[0].connection_id = 'unrelated-uart-generation';
    request.resolve({task}); await drain();
    if (mismatch === 'usb') {
      h.take('/api/flash-capabilities?target_id=').resolve({...verifiedDownloadCapabilities,target_generation:'another-generation'});
      await drain();
    }
    assert.match(h.get('fl-status').textContent,/响应与请求不匹配|USB 刷机连接已变化/);
    assert.equal(h.get('fl-prepare-board').disabled,true);
    h.get('fl-prepare-board').click(); h.api.refreshUSB(); await drain();
    assert.equal(h.requests.length,0);
    h.get('fl-recover').click(); await drain();
    const recovery = h.take('/api/task?request_id=');
    assert.equal(new URL(recovery.url,'http://test').searchParams.get('request_id'),request.payload.request_id);
    recovery.resolve({error:'task not found'},404); await drain();
    assert.equal(h.get('fl-recover').hidden,false);
    assert.equal(h.requests.length,0);
  }
});

test('an authenticated exact target disappearance ends controlled setup without a fallback probe or write', async () => {
  const h = harness(new Map());
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  const request = await startControlledDownload(h);
  request.resolve({task:controlledDownloadTask(request.payload.request_id)}); await drain();
  h.take('/api/flash-capabilities?target_id=').resolve({error:'USB target generation changed'},409); await drain();
  assert.match(h.get('fl-status').textContent,/USB 刷机连接已变化/);
  assert.equal(h.get('fl-recover').hidden,true);
  assert.equal(h.requests.length,0);
});

test('a recovered terminal control task proven not issued restores setup without resetting the board', async () => {
  const storage = new Map(), h = harness(storage);
  await openWithoutUSB(h,'normal',controlledDownloadCapabilities);
  const request = await startControlledDownload(h);
  request.reject(new Error('lost admission response')); await drain();
  const refreshed = harness(storage);
  refreshed.api.open(controlledBoard);
  refreshed.take('/api/task?request_id=').resolve({task:controlledDownloadTask(request.payload.request_id,
    {state:'failed',outcome:'not-issued',error:'controller unavailable',result:{cleanup_confirmed:true}})}); await drain();
  refreshed.take('/api/flash-capabilities?key=').resolve({...controlledDownloadCapabilities,supported:false}); await drain();
  refreshed.take('/api/tasks').resolve({tasks:[]}); await drain();
  refreshed.take('/api/flash-discover').resolve({targets:[]}); await drain();
  refreshed.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'new-wiring'}}); await drain();
  assert.equal(refreshed.get('fl-prepare-board').disabled,false);
  assert.equal(refreshed.get('fl-recover').hidden,true);
  assert.equal(refreshed.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-target'),false);
});

test('a loader without disk inventory requires explicit write confirmation after download mode', async () => {
  const h = harness(new Map()); await openWithoutUSB(h, 'fast');
  h.get('fl-fast-url').value='https://images.example/os.tar.gz?key=temporary'; h.get('fl-fast-url').emit('input');
  assert.equal(h.get('fl-fast-start').disabled, false);
  assert.equal(h.get('fl-fast-start').textContent,'准备设备并核对写入范围');
  await confirmDownload(h, 'fl-fast-start', {...usbCapabilities,storage_inventory_supported:false});
  assert.equal(h.get('fl-fast-start').textContent,'确认覆盖并刷写');
  assert.equal(h.requests.length,0);
  h.get('fl-fast-start').click();
  const stream = h.take('/api/flash-stream');
  assert.equal(stream.payload.target_generation,scopedUSB.target_generation);
  assert.equal(stream.payload.serial,board.serial);
  assert.equal(stream.payload.system_storage,'auto');
  assert.equal(stream.payload.verify_archive,false);
  assert.equal(stream.payload.url,'https://images.example/os.tar.gz?key=temporary');
  stream.reject(new Error('response lost')); await drain();
  assert.equal(h.get('fl-fast-start').disabled,true);
  h.get('fl-recover').click();
  assert.match(h.take('/api/task?request_id=').url,new RegExp(stream.payload.request_id));
  assert.equal(h.requests.some(r => r.payload),false);
});

test('the locked image draft stays bound throughout USB target preparation', async () => {
  const h = harness(); await openWithoutUSB(h, 'fast');
  const url = h.get('fl-fast-url');
  const selected = 'https://images.example/first.tar.gz';
  url.value = selected; url.emit('input');
  const preparing = confirmDownload(h, 'fl-fast-start', {...usbCapabilities,storage_inventory_supported:false});
  assert.equal(url.disabled,true);
  url.value = 'https://images.example/replacement.tar.gz'; url.emit('input');
  await preparing;
  assert.equal(h.requests.length,0);
  h.get('fl-fast-start').click();
  assert.equal(h.take('/api/flash-stream').payload.url,selected);
  assert.equal(url.value,selected);
  assert.equal(h.requests.some(r => r.url === '/api/flash-stream'),false);
});

test('a USB helper with fewer capabilities retains the requested checksum and never substitutes a write', async () => {
  const h = harness(); await openWithoutUSB(h,'fast');
  const url = h.get('fl-fast-url'); url.value = 'https://images.example/os.tar.gz'; url.emit('input');
  const verify = h.get('fl-fast-verify-archive'); verify.checked = true; verify.emit('change');
  await confirmDownload(h,'fl-fast-start',{...usbCapabilities,stream_flash_extended:false,chip:'k3'});
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.equal(h.get('fl-fast-checksum-field').hidden,false); assert.equal(verify.checked,true);
  assert.equal(verify.disabled,false); assert.equal(h.requests.some(r=>r.url==='/api/flash-stream'),false);
  assert.match(h.get('fl-fast-media-hint').textContent,/SHA-256/);
  assert.equal(h.get('fl-stream-use-normal').hidden,true);
  verify.checked = false; verify.emit('change');
  assert.equal(h.get('fl-fast-checksum-field').hidden,true);
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/flash-stream'),false);
});

test('limited URL helpers offer a normal download without submitting a flash', async () => {
  for (const [chip,extended,file] of [['k1',false,'os.zip'],['k3',false,'os.zip'],['k1',true,'Debian-13-Firmware-K1-v1.tar.gz']]) {
    const h = harness(), target = {...scopedUSB,chip};
    const caps = {...usbCapabilities,chip,k1_disk_write:chip === 'k1',stream_flash_extended:extended,stream_nor_supported:false};
    h.api.open(target,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target,capabilities:caps}); await drain();
    const start = h.get('fl-fast-start'), url = h.get('fl-fast-url'), normal = h.get('fl-stream-use-normal');
    assert.equal(normal.hidden,true);
    if (!extended) assert.match(h.get('fl-fast-media-hint').textContent,/TAR.*系统盘/);
    url.value = 'https://images.example.test/'; url.emit('input');
    assert.equal(normal.hidden,true);
    const selected = 'https://images.example.test/'+file;
    url.value = selected; url.emit('input');
    assert.equal(start.disabled,true);
    assert.equal(normal.hidden,false);
    assert.equal(h.requests.length,0);
    normal.click(); normal.click();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target,capabilities:caps}); await drain();
    const request = h.take('/api/image-download');
    assert.equal(request.payload.url,selected);
    assert.equal(h.get('flash-dialog').dataset.flow,'normal');
    assert.equal(h.requests.length,0);
  }
});

test('an older helper cannot continue a stale URL or an uncertain write in standard mode', async () => {
  const h = harness(), source = 'https://images.example.test/os.zip';
  const caps = {...usbCapabilities,stream_flash_extended:false,stream_nor_supported:false};
  h.api.open(scopedUSB,null,false,'fast'); h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:scopedUSB,capabilities:caps}); await drain();
  h.get('fl-fast-url').value=source; h.get('fl-fast-url').emit('input');
  h.get('fl-stream-use-normal').click();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const pending = h.take('/api/flash-target');
  h.get('fl-close').click();
  pending.resolve({target:scopedUSB,capabilities:caps}); await drain();
  assert.equal(h.requests.length,0);
  h.api.open(scopedUSB,{id:'bad-digest',kind:'flash',state:'failed',error:'镜像无效: image-invalid',
    flash:{operation:'stream',source_url:'https://images.example.test/os.tar',write_result:'partial-or-unknown',
      verify_result:'not-completed'}},null,'fast'); await drain();
  h.take('/api/flash-events?id=bad-digest').resolve({events:[],next_after:0});
  h.take('/api/flash-capabilities').resolve(caps); await drain();
  assert.equal(h.get('fl-stream-use-normal').hidden,true);
  assert.match(h.get('fl-task-status').textContent,/介质可能只写入了一部分.*image-invalid/);
  h.get('fl-stream-use-normal').click(); await drain();
  assert.equal(h.requests.length,0);
});

test('stream integrity failures distinguish partial writes from rejected inputs on reopen', async () => {
  for (const [code,stored,result,partial] of [
    ['archive-checksum-mismatch','partial-or-unknown','not-started',true],
    ['checksum-mismatch','not-started',{status:'unknown-or-partial'},true],
    ['image-invalid','not-started','not-started',false],
    ['stream-layout-missing','not-started','not-started',false],
    ['stream-layout-missing','partial-or-unknown','not-started',true],
  ]) {
    const h = harness();
    h.api.open(scopedUSB,{id:'check',kind:'flash',state:'failed',error:'URL flash executor failed: '+code,
      flash:{operation:'stream',source_url:'https://images.example.test/test.zip',write_result:stored,
        verify_result:'not-completed'},result:{write_result:result}},null,'fast'); await drain();
    h.take('/api/flash-events?id=check').resolve({events:[],next_after:0});
    h.take('/api/flash-capabilities').resolve(usbCapabilities); await drain();
    const message = h.get('fl-task-status').textContent;
    assert.ok(message.includes(code));
    assert.equal(message.includes('介质可能只写入了一部分'),partial);
    assert.equal(h.get('fl-stream-use-normal').hidden,partial);
  }
});

test('partial package checks never imply a verified archive', async () => {
  const h = harness();
  h.api.open(scopedUSB,{id:'partial',kind:'flash',state:'completed',
    flash:{operation:'stream',write_result:'completed',verify_result:'partial-package-digests'}},null,'fast'); await drain();
  const summary = h.get('fl-results').textContent;
  assert.match(summary,/包内文件摘要未全部核实/);
  assert.doesNotMatch(summary,/整包.*通过|partial-package-digests/);
});

test('a rejected streaming archive carries its original URL into standard flashing', async () => {
  const h = harness(), checksum = 'a'.repeat(64);
  const failed = {id:'stream-order',kind:'flash',state:'failed',error:'镜像布局不支持极速刷机: stream-layout-order',
    flash:{operation:'stream',write_result:'not-started',source_url:'https://images.example/os.tar.gz',source_sha256:checksum}};
  h.api.open(scopedUSB,failed,null,'fast'); await drain();
  assert.equal(h.get('fl-stream-use-normal').hidden,false);
  h.get('fl-stream-use-normal').click();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:scopedUSB,capabilities:usbCapabilities}); await drain();
  const download = h.take('/api/image-download');
  assert.equal(download.payload.url,failed.flash.source_url);
  assert.equal(download.payload.sha256,checksum);
  assert.equal(h.get('flash-dialog').dataset.flow,'normal');
  assert.equal(h.requests.some(r=>r.url==='/api/flash-stream'||r.url==='/api/task-start'),false);
});

test('a new ZIP can request the published archive checksum and offers ordinary flashing if Range is absent', async () => {
  const h = harness(new Map()); await openWithoutUSB(h, 'fast');
  const url = 'https://images.example/Buildroot-next.zip';
  h.get('fl-fast-url').value = url; h.get('fl-fast-url').emit('input');
  h.get('fl-fast-verify-archive').checked = true; h.get('fl-fast-verify-archive').emit('change');
  await confirmDownload(h, 'fl-fast-start', {...usbCapabilities,storage_inventory_supported:false});
  assert.equal(h.requests.length,0);
  h.get('fl-fast-start').click();
  const start = h.take('/api/flash-stream');
  assert.equal(start.payload.url, url);
  assert.equal(start.payload.verify_archive, true);
  start.resolve({task:{id:'zip-no-range',kind:'flash',state:'failed',error:'不支持 HTTP Range: stream-range-unsupported',
    flash:{operation:'stream',source_url:url,write_result:'not-started'}}}); await drain();
  assert.equal(h.get('fl-stream-use-normal').hidden, false);
  assert.equal(h.get('fl-stream-use-builtin').hidden, true);
});

test('a completed or uncertain stream write receipt suppresses redo offers from an older failure snapshot', async () => {
  for (const write_result of ['completed','partial-or-unknown',{status:'unknown-or-partial'}]) {
    const h=harness();
    const failed={id:'stream-result',kind:'flash',state:'failed',error:'分区表后置: stream-layout-builtin-available',
      result:{write_result},flash:{operation:'stream',write_result:'not-started',source_url:'https://images.example/os.tar.gz',
        target_id:scopedUSB.target_id,target_generation:scopedUSB.target_generation,
        builtin_layout:{system_disk:'nvme:0',choices:[{name:'Debian.tar.gz',family:'debian',archive_sha256:'a'.repeat(64)}]}}};
    h.api.open(scopedUSB,failed,null,'fast');await drain();
    assert.equal(h.get('fl-stream-use-normal').hidden,true);
    assert.equal(h.get('fl-stream-use-builtin').hidden,true);
    assert.doesNotMatch(h.get('fl-execution-title').textContent,/等待确认分区表/);
  }
});

test('built-in layout selection offers the filename match, accepts manual choice and waits for disk confirmation', async () => {
  const h = harness();
  const debian = 'a'.repeat(64), bianbu = 'b'.repeat(64);
  const failed = {id:'a'.repeat(24),kind:'flash',state:'failed',error:'分区表后置: stream-layout-builtin-available',
    flash:{operation:'stream',write_result:'not-started',media:['system','nor'],source_url:'https://images.example/os.tar.gz',
      target_id:scopedUSB.target_id,target_generation:scopedUSB.target_generation,builtin_layout:{system_disk:'nvme:0',
        recommended_sha256:debian,choices:[{name:'Debian.tar.gz', family:'debian', archive_sha256:debian},
          {name:'Bianbu.tar.gz', family:'bianbu', archive_sha256:bianbu}]}}};
  h.api.open(scopedUSB,failed,null,'fast'); await drain();
  assert.equal(h.get('fl-stream-use-normal').hidden,false);
  assert.equal(h.get('fl-stream-use-builtin').hidden,false);
  assert.match(h.get('fl-execution-title').textContent,/等待确认分区表/);
  assert.equal(h.get('fl-progress').hidden,true);
  h.get('fl-stream-use-builtin').click(); await drain();
  assert.equal(h.get('fl-reenter-dialog').open,true);
  assert.match(h.get('fl-reenter-description').textContent,/nvme:0/);
  assert.match(h.get('fl-reenter-description').textContent,/同时按 NOR 分区表写入/);
  assert.equal(h.get('fl-builtin-layout-choice').value,'auto');
  h.get('fl-reenter-cancel').click(); await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/flash-stream'),false);
  h.get('fl-stream-use-builtin').click();
  h.get('fl-builtin-layout-choice').value = bianbu;
  h.get('fl-builtin-layout-choice').emit('change');
  h.get('fl-reenter-submit').click(); await drain();
  const start = h.take('/api/flash-stream');
  assert.equal(start.payload.builtin_layout_from,failed.id);
  assert.equal(start.payload.builtin_layout_sha256,bianbu);
  assert.equal(start.payload.target_id,scopedUSB.target_id);
  assert.equal('url' in start.payload,false);
  assert.equal('system_storage' in start.payload,false);
});

test('device RAM boot keeps the chosen image through download mode and starts on one confirmation', async () => {
  const h = harness(); await openWithoutUSB(h,'ram');
  const os = {...artifact, name:'Debian-K3.tar.gz'};
  h.get('fl-cache').click(); h.chooseImage(os);
  await confirmDownload(h,'fl-ram-boot',{...usbCapabilities,artifacts:[os]});
  const start = h.take('/api/task-start');
  assert.equal(start.payload.kind,'ram-boot');
  assert.equal(start.payload.artifact_id,artifact.id);
  assert.equal(start.payload.target_id,scopedUSB.target_id);
  assert.equal(start.payload.binding_revision,usbCapabilities.binding_revision);
  assert.equal(h.requests.some(r => r.payload),false);
});

test('an uncertain RAM boot reads only the original request and validates the returned task', async () => {
  const h = harness(new Map());
  await openWithoutUSB(h,'ram');
  const os = {...artifact, name:'Debian-K3.tar.gz'};
  h.get('fl-cache').click(); h.chooseImage(os);
  await confirmDownload(h,'fl-ram-boot',{...usbCapabilities,artifacts:[os]});
  const start = h.take('/api/task-start');
  start.reject(new Error('lost admission')); await drain();
  assert.equal(h.get('fl-recover').hidden,false);
  h.get('fl-recover').click(); const wrong = h.take('/api/task?request_id=');
  assert.equal(new URL(wrong.url,'https://example.test').searchParams.get('request_id'), start.payload.request_id);
  wrong.resolve({task:{id:'unrelated-boot',kind:'ram-boot',state:'running',request_id:'unrelated'}}); await drain();
  assert.equal(h.get('fl-recover').hidden,false);
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/flash-events')),false);
  h.get('fl-recover').click(); const original = h.take('/api/task?request_id=');
  assert.equal(original.url, wrong.url);
  original.resolve({task:{id:'original-boot',kind:'ram-boot',state:'running',cancel_requested:true,request_id:start.payload.request_id}}); await drain();
  assert.match(h.get('fl-task-id').textContent,/original-boot/);
  assert.match(h.get('fl-task-status').textContent,/取消内存启动/);
  assert.doesNotMatch(h.get('fl-task-status').textContent,/部分写入/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'),false);
});

test('entering download leaves the port free until the operator asks to read storage', async () => {
  const h = harness(); await openWithoutUSB(h,'normal');
  const setupChildren = h.get('fl-setup').children;
  // The bound-board entry is the first setup section; the board section still sits directly before the image section.
  assert.equal(setupChildren.indexOf(h.get('fl-connect')), setupChildren.indexOf(h.get('fl-image-section')) - 1);
  assert.equal(h.get('fl-board-name').textContent, board.label || board.key);
  assert.match(h.get('fl-board-identity').textContent, new RegExp(board.serial));
  assert.equal(h.get('fl-prepare-board').hidden, false);
  assert.equal(h.get('fl-prepare-board').disabled, false);
  assert.equal(h.get('fl-prepare-label').textContent,'进入下载模式');
  assert.doesNotMatch(h.get('fl-status').textContent, /可由 DeckLab/);
  await confirmDownload(h,'fl-prepare-board');
  assert.equal(h.requests.length,0);
  assert.equal(h.get('fl-prepare-label').textContent,'读取设备存储');
  h.get('fl-prepare-board').click();
  const read = h.take('/api/task-start');
  assert.equal(read.payload.kind,'nor-backup');
  assert.equal(read.payload.target_id,scopedUSB.target_id);
  assert.equal(read.payload.read_system,true);
  assert.ok(!('artifact_id' in read.payload));
  assert.equal(h.requests.some(r => r.payload),false);
});

test('partition mode keeps the same download shortcut next to the board', async () => {
  const h = harness();
  await openWithoutUSB(h, 'normal', {...capabilities, storages:[]});
  h.get('fl-mode').value = 'partitions';
  h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-partition-setup').hidden, false);
  assert.equal(h.get('fl-partition-list').hidden, true);
  assert.equal(h.get('fl-prepare-board').hidden, false);
  assert.equal(h.get('fl-plan').hidden, true);
  assert.equal(h.get('fl-partition-read').hidden, true);
  assert.equal(h.requests.some(r => r.payload), false);
  await confirmDownload(h, 'fl-prepare-board', {...usbCapabilities, storages:[], chip:'k1',
    storage_inventory_supported:false});
  const read = h.take('/api/task-start');
  assert.equal(read.payload.kind, 'nor-backup');
  assert.equal(read.payload.target_id, scopedUSB.target_id);
  assert.equal('artifact_id' in read.payload, false);
  assert.equal('read_system' in read.payload, false);
  read.resolve({task:{id:'k1-partition-read', kind:'flash', state:'running',
    progress:{phase:'reading-nor'}, flash:{operation:'nor-workspace',write_result:'not-started',k1_nor_only:true}}});
  await drain();
  assert.equal(h.get('fl-partition-read').hidden, true);
  assert.equal(h.get('fl-prepare-board').hidden, true);
  assert.match(h.get('fl-partition-setup-note').textContent, /正在准备设备并读取分区布局/);
  assert.equal(h.requests.some(r => r.payload), false);
});

test('the download shortcut checks for an already-connected board before resetting', async () => {
  const h = harness();
  await openWithoutUSB(h, 'normal');
  const target = {...scopedUSB,mode:'loader'};
  h.get('fl-prepare-board').click();
  h.take('/api/flash-discover').resolve({targets:[otherUSB,target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:{...usbCapabilities,chip:'k3'}}); await drain();
  assert.equal(h.get('fl-prepare-board').hidden,false);
  assert.equal(h.get('fl-prepare-label').textContent,'读取设备存储');
  assert.equal(h.requests.some(r=>r.url.startsWith('/api/hardware') || r.url==='/api/task-start'),false);
});

test('normal preview asks before reset and resumes preview for the original image and USB target', async () => {
  const h = harness(); await openWithoutUSB(h,'normal');
  h.get('fl-cache').click(); h.chooseImage(artifact);
  h.take('/api/image-prepare').resolve({task:{id:'prepared-image',state:'completed'}}); await drain();
  assert.equal(h.get('fl-plan').disabled,false);
  await confirmDownload(h,'fl-plan');
  assert.match(h.get('fl-reenter-description').textContent,/再预览写入范围/);
  const preview = h.take('/api/flash-plan');
  assert.equal(preview.payload.artifact_id,artifact.id);
  assert.equal(preview.payload.target_generation,scopedUSB.target_generation);
  preview.resolve({plan:{id:'preview-after-download',ready:true,writes:[{storage:'disk-a',partition:'rootfs-a',size:32}]}}); await drain();
  assert.equal(h.get('fl-start').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('cancelling download confirmation retains the draft and closing the workspace prevents late reset', async () => {
  for (const closeWorkspace of [false,true]) {
    const h = harness(); await openWithoutUSB(h,'normal');
    h.get('fl-cache').click(); h.chooseImage(artifact);
    h.take('/api/image-prepare').resolve({task:{id:'prepared-image',state:'completed'}}); await drain();
    h.get('fl-plan').click();
    h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
    const wiring = h.take('/api/hardware');
    if (closeWorkspace) h.get('fl-close').click();
    wiring.resolve({actions:['enter-download'],wiring:{revision:'revision-2'}}); await drain();
    if (!closeWorkspace) {
      assert.equal(h.get('fl-reenter-dialog').open,true);
      h.get('fl-reenter-cancel').click(); await drain();
      assert.equal(h.get('fl-plan').disabled,false);
      assert.equal(h.get('fl-artifact').value,artifact.id);
    }
    assert.ok(!h.get('fl-reenter-dialog').open);
    h.get('fl-reenter-submit').click(); await drain();
    assert.equal(h.requests.some(r=>r.payload),false);
  }
});

test('closing after download confirmation prevents a delayed control receipt from starting the original action', async () => {
  const h = harness(); await openWithoutUSB(h,'fast');
  h.get('fl-fast-url').value='https://images.example/os.tar.gz'; h.get('fl-fast-url').emit('input');
  h.get('fl-fast-start').click();
  h.take('/api/flash-discover').resolve({targets:[]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'revision-2'}}); await drain();
  h.get('fl-reenter-submit').click(); await drain();
  const control = h.take('/api/task-start');
  h.get('fl-close').click();
  control.resolve({task:{id:'pending-control',state:'completed'}}); await drain();
  assert.equal(h.requests.length,0);
});

test('legacy download preparation rejects a serial match returned for a different enumerated USB attachment', async () => {
  const h = harness(); await openWithoutUSB(h,'normal');
  h.get('fl-prepare-board').click();
  h.take('/api/flash-discover').resolve({targets:[otherUSB]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'legacy-wiring'}}); await drain();
  h.take('/api/task-start').resolve({task:{id:'legacy-download',state:'completed'}}); await drain();
  const anonymous = {...scopedUSB,serial:'',mode:'bootrom',console_link:null};
  h.take('/api/flash-discover').resolve({targets:[anonymous]}); await drain();
  const inspected = h.take('/api/flash-target');
  assert.equal(inspected.payload.target_id,anonymous.target_id);
  assert.equal(inspected.payload.target_generation,anonymous.target_generation);
  inspected.resolve({target:{...scopedUSB,target_generation:'unrelated-loader'},capabilities:usbCapabilities}); await drain();
  assert.match(h.get('fl-status').textContent,/原 USB 刷机连接已变化/);
  assert.equal(h.requests.some(r=>r.url.startsWith('/api/tasks') || r.url==='/api/task-start'),false);
  assert.equal(h.get('fl-start').disabled,true);
});

test('ordinary flash without remote control exposes binding and starts no board action', async () => {
  const bindings = [], h = harness(new Map(), {isOwner:()=>true,bindControl:value=>bindings.push(value.serial)});
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...capabilities,supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[]}); await drain();
  h.take('/api/hardware').resolve({actions:[]}); await drain();
  assert.equal(h.get('fl-prepare-board').hidden,true);
  assert.ok(!h.get('fl-reenter-dialog').open);
  assert.equal(h.get('fl-fast-connect').hidden,false);
  assert.equal(h.get('fl-fast-bind').hidden,false);
  assert.match(h.get('fl-status').textContent,/绑定控制槽位/);
  h.get('fl-fast-bind').click(); assert.deepEqual(bindings,[controlledBoard.serial]);
  assert.equal(h.requests.length,0);
});

test('a pre-write loader failure can re-enter download without leaving the flash workspace', async () => {
  const h = harness();
  await openWithoutUSB(h,'normal');
  h.get('fl-cache').click(); h.chooseImage(artifact);
  await confirmDownload(h,'fl-prepare-board');
  h.get('fl-prepare-board').click();
  const error = {id:'failed-loader',kind:'flash',state:'failed',error:'加载器超时: loader-fsbl-timeout',
    flash:{operation:'nor-workspace',write_result:'not-started'}};
  h.take('/api/task-start').resolve({task:error}); await drain();
  h.take('/api/flash-events').resolve({events:[],details:error.flash}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'reentry-wiring'}}); await drain();
  assert.equal(h.get('fl-reenter-dialog').open,true);
  h.get('fl-reenter-cancel').click();
  assert.equal(h.get('fl-reenter-dialog').open,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-reenter').click();
  h.get('fl-reenter-submit').click(); h.get('fl-reenter-submit').click(); await drain();
  h.take('/api/flash-discover').resolve({targets:[scopedUSB]}); await drain();
  const control = h.take('/api/task-start');
  assert.equal(control.payload.kind,'hardware-enter-download');
  assert.equal(control.payload.serial,controlledBoard.serial);
  assert.equal(control.payload.connection_id,controlledBoard.connection_id);
  assert.equal(control.payload.wiring_revision,'reentry-wiring');
  control.resolve({task:{id:'reentered',state:'completed'}}); await drain();
  h.take('/api/flash-discover').resolve({targets:[scopedUSB]}); await drain();
  assert.equal(h.requests.some(r=>r.url==='/api/flash-target'||r.url==='/api/task-start'),false);
  const timer = h.timers.values().next().value; h.timers.clear(); timer(); await drain();
  const fresh = {...scopedUSB,target_generation:'usb-generation-3'};
  h.take('/api/flash-discover').resolve({targets:[scopedUSB,fresh]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation,fresh.target_generation);
  probe.resolve({target:fresh,capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('flash-dialog').open,true);
  assert.equal(h.get('fl-artifact').value,artifact.id);
  assert.match(h.get('fl-status').textContent,/正在读取 NOR 和系统盘信息/);
  const resumed = h.take('/api/task-start');
  assert.equal(resumed.payload.kind,'nor-backup');
  assert.equal(resumed.payload.target_generation,fresh.target_generation);
  assert.notEqual(resumed.payload.inventory_only,true);
});

test('re-entry is only offered with a supported control and a confirmed no-write result', async () => {
  for (const writeResult of ['not-started','unknown-or-partial']) {
    const h = harness();
    await openWithoutUSB(h,'normal');
    await confirmDownload(h,'fl-prepare-board');
    h.get('fl-prepare-board').click();
    const error = {id:'failed-loader',kind:'flash',state:'failed',error:'加载器超时: loader-fsbl-timeout',
      flash:{operation:'nor-workspace',write_result:writeResult}};
    h.take('/api/task-start').resolve({task:error}); await drain();
    h.take('/api/flash-events').resolve({events:[],details:error.flash}); await drain();
    if (writeResult === 'not-started') {
      h.take('/api/hardware').resolve({actions:['reset']}); await drain();
    }
    assert.equal(h.get('fl-reenter-dialog').open,false);
    assert.equal(h.get('fl-reenter').hidden,true);
    assert.equal(h.requests.some(r=>r.url.startsWith('/api/hardware') || r.url==='/api/task-start'),false);
  }
});

test('a failed storage read can redetect the board in place without resetting or losing the image', async () => {
  const h = harness();
  await openWithoutUSB(h,'normal');
  h.get('fl-cache').click(); h.chooseImage(artifact);
  await confirmDownload(h,'fl-prepare-board');
  h.get('fl-prepare-board').click();
  const error = {id:'storage-failure',kind:'flash',state:'failed',error:'flashing executor reported failure（诊断 123456789abc）: target-not-found',
    progress:{phase:'reading-system-metadata'},flash:{operation:'nor-workspace',write_result:'not-started',nor_before:norBackup}};
  h.take('/api/task-start').resolve({task:error}); await drain();
  h.take('/api/flash-events').resolve({events:[],details:error.flash}); await drain();
  assert.equal(h.get('flash-dialog').dataset.stage,'setup');
  assert.match(h.get('fl-task-status').textContent,/读取系统盘版本信息.*已读完 NOR.*8388608 B.*本次未写盘.*重新检测设备.*123456789abc/);
  assert.equal(h.get('fl-new').hidden,false);
  assert.equal(h.get('fl-new').textContent,'重新检测设备');
  h.get('fl-new').click();
  const fresh = {...scopedUSB,target_generation:'fresh-usb'};
  h.take('/api/flash-discover').resolve({targets:[fresh]}); await drain();
  h.take('/api/tasks').resolve({tasks:[error]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_generation,fresh.target_generation);
  probe.resolve({target:fresh,capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('fl-task-status').textContent,'');
  assert.equal(h.get('fl-artifact').value,artifact.id);
  assert.equal(h.get('flash-dialog').open,true);
  assert.equal(h.get('fl-read-nor').disabled,false);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('losing the USB target while writing does not suggest retrying an unknown write', async () => {
  const h = harness();
  const failure = {...norReady,state:'failed',progress:{phase:'writing-gpt'},
    error:'找不到本次操作绑定的 USB 刷机设备（诊断 123456789abc）: target-not-found',
    flash:{...norReady.flash,write_result:'partial-or-unknown',recovery_required:true}};
  h.api.open(norTarget,failure); await drain();
  assert.match(h.get('fl-task-status').textContent,/写入系统盘分区表.*原 USB.*写入结果需要核对.*恢复占用.*123456789abc/);
  assert.doesNotMatch(h.get('fl-task-status').textContent,/本次未写盘|重新检测设备/);
  assert.equal(h.get('fl-new').hidden,true);
});

test('a matching USB target already in download mode bypasses hardware control', async () => {
  const h = harness(); await openWithoutUSB(h,'fast');
  h.get('fl-fast-url').value='https://images.example/os.tar.gz';h.get('fl-fast-url').emit('input');
  h.get('fl-fast-start').click();
  const anonymous = {...scopedUSB,serial:''};
  h.take('/api/flash-discover').resolve({targets:[anonymous,otherUSB]}); await drain();
  h.take('/api/flash-target').resolve({target:{...anonymous,console_link:{state:'linked',serial:board.serial}},
    capabilities:{...usbCapabilities,storage_inventory_supported:false}}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.requests.length,0);
  h.get('fl-fast-start').click();
  const stream = h.take('/api/flash-stream');
  assert.equal(stream.payload.serial,undefined);
  assert.equal(stream.payload.target_generation,scopedUSB.target_generation);
  assert.equal(h.requests.some(r => r.url.startsWith('/api/hardware') || r.url === '/api/task-start' || r.url === '/api/flash-target'),false);
});

test('first-use fast flash offers binding and lets an unpaired BootROM be selected explicitly', async () => {
  const bindings = [];
  const h = harness(new Map(), {isOwner:()=>true, bindControl:board=>bindings.push(board.serial)});
  h.api.open(controlledBoard, null, false, 'fast');
  h.take('/api/flash-capabilities').resolve({...capabilities,supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[]}); await drain();
  h.take('/api/hardware').resolve({actions:[]}); await drain();
  assert.equal(h.get('fl-fast-bind').hidden,false);
  h.get('fl-fast-bind').click(); assert.deepEqual(bindings,[controlledBoard.serial]);
  h.get('fl-fast-url').value='https://images.example/os.tar.gz';h.get('fl-fast-url').emit('input');
  h.api.refreshUSB();
  const unpaired = {...scopedUSB,serial:'',console_link:{state:'paired'}};
  h.take('/api/flash-discover').resolve({targets:[unpaired,otherUSB]}); await drain();
  h.take('/api/flash-target').resolve({target:unpaired,capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('fl-target-picker').hidden,false);
  assert.deepEqual(h.get('fl-device').children.map(node=>node.value),['',unpaired.target_id]);
  assert.equal(h.requests.length,0);
  h.get('fl-device').value=unpaired.target_id; h.get('fl-device').emit('change');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:unpaired,capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.get('fl-fast-url').value,'https://images.example/os.tar.gz');
  assert.equal(boundPanel(h).hidden, true);
  assert.equal(h.paths.includes('/api/control-slots'), false);
  assert.equal(h.requests.length,0);
});

test('normal flash exposes enumerated USB without a serial and rejects a conflicting selection probe', async () => {
  const h = harness();
  h.api.open(controlledBoard, null, false, 'normal');
  h.take('/api/flash-capabilities').resolve({...capabilities,supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const usb = {...scopedUSB,serial:'',label:'USB 2.3',mode:'unknown',supported:false,console_link:null,
    usb:{port_path:[2,3],vendor_id:13852,product_id:4097}};
  h.take('/api/flash-discover').resolve({available:true,targets:[usb,otherUSB]}); await drain();
  h.take('/api/flash-target').resolve({target:usb,capabilities:usbCapabilities}); await drain();
  h.take('/api/hardware').resolve({actions:[]}); await drain();
  assert.equal(h.get('fl-target-picker').hidden,false);
  assert.deepEqual(h.get('fl-device').children.map(o=>o.value),['',usb.target_id]);
  h.get('fl-device').value=usb.target_id; h.get('fl-device').emit('change');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const selected=h.take('/api/flash-target');
  assert.equal(selected.payload.target_generation,usb.target_generation);
  selected.resolve({target:{...usb,console_link:{state:'mismatch'}},capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('fl-board-context').hidden,false);
  assert.equal(h.get('fl-read-nor').disabled,true);
  assert.equal(h.requests.length,0);
});

test('fast flash lists verified disks from the prepared USB generation and waits for an explicit choice', async () => {
  const h = harness(new Map()); await openWithoutUSB(h, 'fast');
  h.get('fl-fast-url').value='https://images.example/os.tar.gz';
  assert.equal(h.get('fl-read-nor').hidden,true);
  assert.equal(h.get('fl-fast-read-disks').textContent,'进入下载模式并读盘');
  await confirmDownload(h,'fl-fast-read-disks');
  const read=h.take('/api/task-start');
  assert.equal(read.payload.inventory_only,true);
  assert.equal(read.payload.read_system,true);
  assert.equal(read.payload.include_versions,undefined);
  const replacement={...scopedUSB,target_generation:'prepared-generation',mode:'loader',supported:true};
  const inventory={storages:[{id:'scsi:0',size:100,capacity_verified:true},
    {id:'nvme:0',size:200,capacity_verified:true},{id:'mmc:0',size:0,capacity_verified:false}]};
  const ready={id:'fast-inventory',kind:'flash',state:'completed',request_id:read.payload.request_id,
    result:{target_generation:replacement.target_generation},flash:{operation:'storage-inventory',storage_inventory:inventory}};
  read.resolve({task:ready}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[replacement]}); await drain();
  h.take('/api/tasks').resolve({tasks:[ready]}); await drain();
  const refreshed = h.take('/api/flash-capabilities?target_id=');
  assert.match(refreshed.url,/target_generation=prepared-generation/);
  refreshed.resolve({...usbCapabilities,...replacement}); await drain();
  const select=h.get('fl-fast-storage');
  assert.equal(select.children.find(node=>node.value==='auto').disabled,true);
  assert.equal(select.children.find(node=>node.value==='mmc:0').disabled,true);
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.equal(h.requests.length,0);
  select.value='scsi:0'; select.emit('change');
  assert.equal(h.get('fl-fast-disk-status').textContent,'');
  assert.equal(h.get('fl-fast-read-disks').textContent,'读取磁盘列表');
  h.get('fl-fast-read-versions').checked=true;
  h.get('fl-fast-read-versions').emit('change');
  assert.equal(h.get('fl-fast-read-disks').textContent,'读取分区与系统版本');
  h.get('fl-fast-read-disks').click();
  const inspect=h.take('/api/task-start');
  assert.equal(inspect.payload.inventory_only,true);
  assert.equal(inspect.payload.include_versions,true);
  assert.equal(inspect.payload.target_generation,replacement.target_generation);
  const versionInventory={...inventory, storages:[{...inventory.storages[0], partitions:[
    {name:'rootfs',offset:10,size:30,content:{version:'Debian GNU/Linux 13',
      versions:[{value:'Debian GNU/Linux 13',source:'os-release'}]}}]}, ...inventory.storages.slice(1)]};
  const versions={...ready,id:'fast-disk-versions',request_id:inspect.payload.request_id,
    flash:{...ready.flash,include_versions:true,storage_inventory:versionInventory}};
  inspect.resolve({task:{id:versions.id,kind:'flash',state:'running',request_id:versions.request_id,
    progress:{phase:'reading-system-metadata',done:1843200},flash:{operation:'storage-inventory',write_result:'not-started'}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-fast-store').disabled,false);
  assert.equal(h.get('fl-fast-url').disabled,false);
  assert.equal(h.get('fl-fast-start').disabled,true);
  assert.equal(h.get('fl-fast-read-disks').disabled,true);
  assert.equal(h.get('fl-cancel').textContent,'取消读取');
  assert.equal(h.get('fl-execution-title').textContent,'读取设备存储');
  h.get('fl-fast-store').click();
  const poll=Array.from(h.timers.values())[0];
  h.timers.clear(); poll();
  h.take('/api/task?id=fast-disk-versions').resolve({task:versions}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[replacement]}); await drain();
  const selectedURL='https://images.example/selected-during-read.tar.gz';
  h.chooseImage({url:selectedURL});
  assert.equal(h.get('fl-fast-start').disabled,true);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-storage-details').hidden,false);
  assert.equal(h.get('fl-storage-details').open,true);
  assert.match(h.get('fl-system-parts').textContent,/Debian GNU\/Linux 13/);
  assert.match(h.get('fl-system-parts').children[0].children[0].textContent,/Debian GNU\/Linux 13/);
  assert.equal(h.get('fl-boot-config').hidden,true);
  assert.equal(h.get('flash-dialog').dataset.flow,'fast');
  assert.equal(select.value,'scsi:0');
  assert.equal(h.requests.length,0);
  h.get('fl-fast-start').click();
  const start=h.take('/api/flash-stream');
  assert.equal(start.payload.url,selectedURL);
  assert.equal(start.payload.system_storage,'scsi:0');
  assert.deepEqual(start.payload.media,['system']);
  assert.equal(start.payload.target_generation,replacement.target_generation);
});

test('fast disk picker restores verified disks only for the same USB generation and hides manual slots', async () => {
  const target = {...scopedUSB, mode:'loader', chip:'k3'};
  const read = {id:'recent-inventory',kind:'flash',state:'completed',result:{target_generation:target.target_generation},
    flash:{operation:'storage-inventory',target_id:target.target_id,storage_inventory:{storages:[
      {id:'nvme:0',size:128000,capacity_verified:true},{id:'scsi:0',size:128100,capacity_verified:true}]}}};
  for (const generation of [target.target_generation, 'new-usb-generation']) {
    const h = harness(), selected = {...target, target_generation:generation};
    h.api.open(selected,null,false,'fast');
    h.take('/api/tasks').resolve({tasks:[read]}); await drain();
    h.take('/api/flash-target').resolve({target:selected,capabilities:usbCapabilities}); await drain();
    const select = h.get('fl-fast-storage');
    const expected = generation === target.target_generation ? ['auto','','nvme:0','scsi:0'] : ['auto'];
    assert.deepEqual(select.children.map(option => option.value),expected);
    assert.equal(h.requests.length,0, 'the picker does not trigger a hardware read on open');
    h.get('fl-fast-manual-disks').click();
    const manual = select.children[select.children.length-1];
    assert.match(manual.getAttribute('label'),/尚未探测/);
    assert.equal(manual.children[0].value,'usb:0');
    assert.equal(manual.children[1].value,'mmc:0');
    select.value = 'usb:0'; select.emit('change');
    assert.equal(select.value, 'usb:0');
    h.get('fl-fast-manual-disks').click();
    assert.deepEqual(select.children.map(option => option.value),expected);
    assert.notEqual(select.value,'usb:0');
  }
});

test('ending ordinary preparation rediscovers the same port and enables EEPROM without another storage read', async () => {
  const h = harness(), target = {...scopedUSB, mode:'loader', usb:{port_path:[3,4,3]}};
  const preparation = {...norReady, flash_targets:[{target_id:target.target_id,generation:target.target_generation}]};
  h.api.open(target, preparation); await drain();
  h.get('fl-cancel').click();
  h.take('/api/task-cancel').resolve({task:{...preparation,state:'cancelled',
    flash:{...preparation.flash,write_result:'not-started'}}}); await drain();
  const current = {...target,target_generation:'after-preparation'};
  h.take('/api/flash-discover').resolve({targets:[otherUSB,current]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_id,target.target_id);
  probe.resolve({target:current,capabilities:usbCapabilities}); await drain();
  assert.equal(h.requests.some(r => r.url === '/api/task-start'),false);
  assert.equal(h.get('fl-identity-read').disabled,false);
  h.get('fl-identity-read').click();
  const read = h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');
  assert.equal(read.payload.target_generation,current.target_generation);
});

test('fast flash explains a standard preparation hold and resumes only the original USB target', async () => {
  const h = harness();
  const target = {...scopedUSB, mode:'loader', chip:'k3'};
  const preparation = {id:'ordinary-preparation', kind:'flash', state:'running',
    flash_targets:[{target_id:target.target_id, generation:target.target_generation}],
    progress:{phase:'awaiting-selection'},
    flash:{operation:'nor-workspace', write_result:'not-started',
      selection_deadline:Date.now()/1000+600,
      inspection:{layout_digest:'read-only-layout', storages:[]}}};
  h.api.open(null, null, true, 'fast');
  h.take('/api/flash-discover').resolve({targets:[otherUSB,target]}); await drain();
  const url = 'https://images.example/os.zip';
  h.get('fl-fast-url').value = url; h.get('fl-fast-url').emit('input');
  h.get('fl-device').value = target.target_id; h.get('fl-device').emit('change');
  h.take('/api/tasks').resolve({tasks:[preparation]}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-capabilities').resolve(usbCapabilities); await drain();
  assert.match(h.get('fl-task-id').textContent,/等待确认.*ordinary-preparation/);
  assert.match(h.get('fl-task-status').textContent,/等待普通刷机确认.*结束准备/);
  assert.equal(h.get('fl-select').hidden,true);
  assert.equal(h.get('fl-fast-start').hidden,true);
  assert.equal(h.get('fl-cancel').textContent,'结束准备');
  assert.equal(h.get('fl-cancel').disabled,false);
  h.get('fl-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.payload.id,preparation.id);
  cancel.resolve({task:{...preparation,state:'cancelled'}}); await drain();
  h.take('/api/flash-discover').resolve({targets:[otherUSB,target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_id,target.target_id);
  probe.resolve({target,capabilities:usbCapabilities}); await drain();
  assert.equal(h.get('fl-fast-url').value,url);
  assert.equal(h.get('fl-fast-start').hidden,false);
  assert.equal(h.get('fl-fast-start').disabled,false);
  assert.equal(h.requests.length,0);
});

test('a physical USB and UART mismatch stops the one-click flow before reset or write', async () => {
  const h = harness(); await openWithoutUSB(h,'fast');
  h.get('fl-fast-url').value='https://images.example/os.tar.gz'; h.get('fl-fast-url').emit('input');
  h.get('fl-fast-start').click();
  const mismatch = {...scopedUSB,serial:otherUSB.serial,console_link:{state:'mismatch',serial:board.serial,usb_serial:otherUSB.serial}};
  h.take('/api/flash-discover').resolve({targets:[mismatch]}); await drain();
  assert.match(h.get('fl-status').textContent,/身份冲突/);
  assert.equal(h.requests.length,0);
});

test('downloading an image and reading the board keep independent progress', async () => {
  const h = harness();
  const target = {...norTarget, mode:'loader',chip:'k3',serial:'SN-K3'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities:{...capabilities,chip:'k3',nor_workspace_supported:true,storage_inventory_supported:true}}); await drain();
  h.get('fl-read-nor').click();
  const read = {...norReady,id:'storage-read',progress:{phase:'reading-nor',done:64,total:128},
    flash:{operation:'nor-workspace',write_result:'not-started',request_serial:target.serial}};
  h.take('/api/task-start').resolve({task:read}); await drain();
  const pollRead = [...h.timers.values()].pop();

  h.get('fl-url').value = 'https://images.example/board.ext4';
  h.get('fl-download').click();
  const download = {id:'image-download',kind:'image-download',state:'running'};
  h.take('/api/image-download').resolve({task:download}); await drain();
  h.take('/api/task?id=image-download').resolve({task:{...download,progress:{done:128,total:512}}}); await drain();
  const pollDownload = [...h.timers.values()].pop();
  assert.equal(h.get('fl-image-transfer').hidden,false);
  assert.equal(h.get('fl-execution').hidden,true);
  assert.match(h.get('fl-image-transfer-text').textContent,/下载镜像到控制机.*25%/);
  assert.match(h.get('fl-read-status').textContent,/读取整片 NOR.*50%/);

  pollRead();
  h.take('/api/task?id=storage-read').resolve({task:{...read,progress:{phase:'reading-system-metadata',done:32,total:128}}}); await drain();
  assert.equal(h.get('fl-image-transfer').hidden,false);
  assert.equal(h.get('fl-execution').hidden,true);
  assert.match(h.get('fl-image-transfer-text').textContent,/下载镜像到控制机.*25%/);
  assert.match(h.get('fl-read-status').textContent,/读取系统盘版本信息.*32 B/);
  assert.doesNotMatch(h.get('fl-read-status').textContent,/128 B|%/);

  pollDownload();
  const artifact = {id:'downloaded-image',name:'board.ext4',size:512,sha256:'a'.repeat(64),state:'ready'};
  h.take('/api/task?id=image-download').resolve({task:{...download,state:'completed',result:{artifact}}}); await drain();
  assert.equal(h.get('fl-image-transfer').hidden,true);
  assert.equal(h.get('fl-execution').hidden,true);
  assert.equal(h.get('fl-artifact').value,artifact.id);
  assert.match(h.get('fl-read-status').textContent,/读取系统盘版本信息.*32 B/);
});

test('a connected K3 allows identity maintenance before an explicit storage read', async () => {
  const h = harness();
  const target = {...norTarget, mode:'loader',chip:'k3',serial:'SN-K3',usb:{port_path:[3,4,3]}};
  const caps = {...capabilities,chip:'k3',nor_workspace_supported:true,storage_inventory_supported:true};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:caps}); await drain();
  assert.equal(h.requests.length,0);
  assert.equal(h.get('fl-identity-read').disabled,false);
  h.get('fl-read-nor').click();
  const read = h.take('/api/task-start');
  assert.equal(read.payload.kind, 'nor-backup');
  assert.equal(read.payload.inventory_only, undefined);
  assert.equal(read.payload.read_system, true);
  assert.equal(read.payload.artifact_id, undefined);
  const running = {...norReady,id:'auto-storage-read',progress:{phase:'backing-up-nor'},
    flash:{operation:'nor-workspace',write_result:'not-started',request_serial:target.serial}};
  read.resolve({task:running}); await drain();
  assert.equal(h.get('fl-read-nor').hidden,true);
  assert.equal(h.get('fl-read-status').hidden,false);
  assert.equal(h.get('fl-cache').disabled,false);
  assert.equal(h.get('fl-files').disabled,false);
  assert.equal(h.get('fl-url').disabled,false);
  h.get('fl-cache').click();
  h.chooseImage({id:'os-disk',name:'os.tar.gz',size:1024, preparation_task:{id:'os-disk-preparation',state:'completed',result:{
    preparation:{layout_version:2,catalogue:[{format:'gpt',name:'partition_universal.json'}]}}}});
  assert.equal(h.get('fl-artifact').value,'os-disk');
  assert.equal(h.get('fl-plan').disabled,true);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.url==='/api/flash-selection'),false);

  const poll = [...h.timers.values()].pop(); poll();
  const inventory = {default_storage:'scsi:0',storages:['scsi:0','nvme:0'].map(id=>({id,size:128000000000,capacity_verified:true}))};
  h.take('/api/task?id=auto-storage-read').resolve({task:{...norReady,id:running.id,
    flash:{...norReady.flash,storage_inventory:inventory}}}); await drain();
  const disk=h.get('fl-target-storage');
  assert.equal(h.get('fl-artifact').value,'os-disk');
  assert.equal(h.get('fl-storage-details').open,true);
  assert.equal(h.get('fl-system').hidden,false);
  assert.equal(h.get('fl-nor-medium').hidden,false);
  assert.equal(disk.value,''); assert.equal(h.get('fl-target-storage-field').hidden,false);
  assert.match(disk.textContent,/SSD.*UFS|UFS.*SSD/);
  assert.equal(h.get('fl-select').disabled,true);
  disk.value='nvme:0';disk.emit('change');
  const preview=h.take('/api/flash-selection');
  assert.equal(preview.payload.target_storage,'nvme:0');
  assert.equal(preview.payload.id,running.id);
  assert.equal(preview.payload.preview,true);
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

test('Built-in Fastboot templates can be copied before a download device is attached', async () => {
  const h = harness(new Map(), {canManageFastbootSequences:() => true});
  const example = {id:'diagnostic',name:'Diagnostic',description:'RAM diagnostic',
    script:'fastboot stage fixture.bin\nfastboot continue',files:['fixture.bin']};
  await open(h);
  const editor = h.get('fl-fastboot-sequence');
  assert.equal(editor.hidden, false);
  editor.open = true; editor.emit('toggle');
  const list = h.take('/api/flash-target');
  assert.deepEqual(list.payload, {action:'sequence-list'});
  list.resolve({presets:[],examples:[example]}); await drain();
  h.get('fl-sequence-example').value = example.id;
  h.get('fl-sequence-example').emit('change');
  h.get('fl-sequence-copy-example').click();
  const copy = h.take('/api/flash-target');
  assert.deepEqual(copy.payload, {action:'sequence-save',example_id:example.id});
  copy.resolve({preset:{...example,id:'copied',revision:'r1',files:{'fixture.bin':'artifact-1'}}}); await drain();
  assert.equal(h.get('fl-sequence-script').value, example.script);
  assert.equal(h.get('fl-sequence-run').textContent, '准备设备');
  assert.equal(h.requests.length,0);
});

test('a saved Fastboot sequence prepares USB through the shared workflow and waits for Run', async () => {
  const h = harness(new Map(), {canManageFastbootSequences:() => true});
  await openWithoutUSB(h,'normal');
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  h.take('/api/flash-target').resolve({presets:[{id:'recipe',revision:'r1',name:'Inspect',script:'getvar:version-IC'}]}); await drain();
  h.get('fl-sequence-picker').value='recipe'; h.get('fl-sequence-picker').emit('change');
  assert.equal(h.get('fl-sequence-run').textContent,'准备设备');
  await confirmDownload(h,'fl-sequence-run',{...usbCapabilities,custom_fastboot_sequence:true});
  assert.equal(h.get('fl-sequence-run').textContent,'运行序列');
  assert.equal(h.requests.length,0);
  h.get('fl-sequence-run').click();
  const submitted = h.take('/api/flash-target');
  assert.equal(submitted.payload.action,'sequence-run');
  assert.equal(submitted.payload.target_generation,scopedUSB.target_generation);
});

test('a verified BootROM attachment reads capabilities without another hardware identity probe', async () => {
  const h = harness();
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const target = {...scopedUSB, mode:'bootrom', supported:true, usb:{port_path:[3,4,2]}};
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const request = h.take('/api/flash-capabilities?target_id=');
  assert.match(request.url, /target_generation=usb-generation-2/);
  assert.match(request.url, new RegExp('serial=' + controlledBoard.serial));
  request.resolve({...usbCapabilities, ...target, custom_fastboot_sequence:true}); await drain();
  assert.equal(h.requests.length, 0);
  assert.match(h.get('fl-board').textContent, /USB 端口 3\.4\.2/);
});

test('remembered flash wiring prioritizes the read-only probe without assuming the board identity', async () => {
  const h = harness();
  h.api.open({...controlledBoard, usb_wiring:{flash:{state:'last_verified', path:'3-4.2'}}});
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const stranger = {...scopedUSB, serial:'', target_id:'other-port', target_generation:'other-generation', usb:{port_path:[3,4,1]}};
  const samePort = {...scopedUSB, serial:'', usb:{port_path:[3,4,2]}};
  h.take('/api/flash-discover').resolve({targets:[stranger,samePort]}); await drain();
  const first = h.take('/api/flash-target');
  assert.equal(first.payload.target_id, samePort.target_id);
  assert.equal('serial' in first.payload, false);
  first.resolve({target:{...samePort, serial:'OTHER-BOARD-42'}}); await drain();
  const second = h.take('/api/flash-target');
  assert.equal(second.payload.target_id, stranger.target_id);
  second.resolve({target:{...stranger, serial:controlledBoard.serial},capabilities:usbCapabilities}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.requests.length, 0);
});

test('the unique known loader port or the only unverified loader verifies the current board', async () => {
  for (const state of ['verified', 'companion', 'mismatch', 'multiple', 'ambiguous', 'only-loader', 'with-verified-other',
    'other-identified-during-probe', 'moved-cable']) {
    const h = harness(new Map(), {isOwner:() => true});
    h.api.open(state === 'companion' ? {...controlledBoard, usb_wiring:{flash:{state:'last_verified', path:'4-2.2'}}} : controlledBoard);
    h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const usb = {port_path:[3,4,2]};
    const hint = state === 'companion' ? {usb_companion_path:[4,2,2]} : state === 'moved-cable' ? {last_verified_serial:'OTHER-BOARD-42'}
      : ['only-loader', 'with-verified-other', 'other-identified-during-probe'].includes(state) ? {}
      : {last_verified_serial:controlledBoard.serial};
    const target = {...scopedUSB, usb, mode:'loader', serial:'', ...hint};
    const other = {...target, usb:{port_path:[3,4,3]}, target_id:'other-usb', target_generation:'other-generation',
      last_verified_serial:state === 'ambiguous' ? controlledBoard.serial : ''};
    const attached = state === 'with-verified-other' ? [{...other, serial:'OTHER-BOARD-42'}, target]
      : state === 'multiple' ? [other,target] : ['ambiguous', 'other-identified-during-probe'].includes(state) ? [target,other] : [target];
    h.take('/api/flash-discover').resolve({targets:attached}); await drain();
    const needsIdentity = {reason:'board-identity-read-required'};
    const initial = h.take('/api/flash-target');
    assert.equal(initial.payload.target_id, target.target_id);
    assert.equal(initial.payload.serial, undefined);
    initial.resolve({target,capabilities:needsIdentity}); await drain();
    if (state === 'other-identified-during-probe') {
      const second = h.take('/api/flash-target');
      assert.equal(second.payload.target_id, other.target_id);
      second.resolve({target:{...other,serial:'OTHER-BOARD-42'},capabilities:usbCapabilities}); await drain();
    }
    if (state === 'ambiguous') {
      const second = h.take('/api/flash-target');
      assert.equal(second.payload.action, undefined);
      second.resolve({target:other,capabilities:needsIdentity}); await drain();
      h.take('/api/hardware').resolve({actions:['enter-download']}); await drain();
      assert.equal(h.requests.length, 0);
      continue;
    }
    const read = h.take('/api/flash-target');
    assert.equal(read.payload.action, 'eeprom-read');
    assert.equal(read.payload.expected_serial, controlledBoard.serial);
    assert.equal(read.payload.target_generation, target.target_generation);
    if (state === 'mismatch') {
      read.resolve({task:{id:'wrong-board',state:'failed',error:'USB 读到的板载序列号与当前开发板不一致，请核对接线。'}});
      await drain();
      assert.match(h.get('fl-status').textContent, /序列号与当前开发板不一致/);
      assert.equal(h.requests.length, 0);
      continue;
    }
    const loader = {...target, serial:controlledBoard.serial, supported:true};
    read.resolve({task:{id:'verified-board',state:'completed',result:{...loader,operation:'eeprom-read'}}}); await drain();
    const verify = h.take('/api/flash-target');
    assert.equal(verify.payload.target_generation, loader.target_generation);
    verify.resolve({target:loader,capabilities:{...usbCapabilities,...loader}}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    assert.match(h.get('fl-board').textContent, /USB 端口 3\.4\.2/);
    assert.equal(h.requests.length, 0);
  }
});

test('an unidentified BootROM waits for Prepare and reuses its USB connection before rebooting', async () => {
  for (const [controlled, knownPort] of [[false, false], [true, true], [true, false]]) {
    const h = harness(new Map(), {isOwner:() => true, canManageFastbootSequences:() => true});
    const target = {...scopedUSB, serial:'', mode:'bootrom', usb:{port_path:[3,4,2]},
      last_verified_serial:knownPort ? controlledBoard.serial : ''};
    const needsIdentity = {target,capabilities:{reason:'board-identity-read-required'}};
    h.api.open(controlledBoard);
    h.take('/api/flash-capabilities').resolve({...capabilities,supported:false, board_serial:controlledBoard.serial,
      controlled_download_supported:controlled}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    h.take('/api/flash-target').resolve(needsIdentity); await drain();
    h.take('/api/hardware').resolve({actions:[]}); await drain();
    assert.match(h.get('fl-status').textContent, /准备设备时会自动核对板载序列号/);
    assert.equal(h.requests.length, 0);
    const editor = h.get('fl-fastboot-sequence');
    editor.open = true; editor.emit('toggle');
    h.take('/api/flash-target').resolve({presets:[{id:'recipe',revision:'r1',name:'Inspect',script:'fastboot getvar version'}]}); await drain();
    h.get('fl-sequence-picker').value='recipe'; h.get('fl-sequence-picker').emit('change');
    h.get('fl-sequence-run').click();
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    const read = h.take('/api/flash-target');
    assert.equal(read.payload.action,'eeprom-read');
    assert.equal(read.payload.expected_serial,controlledBoard.serial);
    const loader = {...target, serial:controlledBoard.serial, mode:'loader', supported:true, target_generation:'new-loader',
      ...(knownPort ? {usb:{port_path:[4,2]}, previous_usb_endpoint:'3.4.2', previous_target_generation:target.target_generation} : {})};
    read.resolve({task:{id:'verified',state:'completed',result:{...loader,operation:'eeprom-read'}}}); await drain();
    const verify = h.take('/api/flash-target');
    assert.equal(verify.payload.target_generation,loader.target_generation);
    verify.resolve({target:loader,capabilities:{...usbCapabilities,...loader,custom_fastboot_sequence:true}}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    assert.equal(h.get('fl-sequence-run').textContent,'运行序列');
    assert.equal(h.requests.length,0);
  }
});

test('Prepare retries a rejected USB probe before offering to reset the board', async () => {
  const h = harness(new Map(), {isOwner:() => true, canManageFastbootSequences:() => true});
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities,supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const target = {...scopedUSB, serial:'', mode:'loader', usb:{port_path:[3,4,2]}};
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/flash-target').resolve({error:'USB endpoint is busy'}, 423); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download']}); await drain();
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  h.take('/api/flash-target').resolve({presets:[{id:'recipe',revision:'r1',name:'Inspect',script:'fastboot getvar version'}]}); await drain();
  h.get('fl-sequence-picker').value='recipe'; h.get('fl-sequence-picker').emit('change');
  h.get('fl-sequence-run').click();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  const retry = h.take('/api/flash-target');
  assert.equal(retry.payload.target_generation,target.target_generation);
  const verified = {...target,serial:controlledBoard.serial,supported:true};
  retry.resolve({target:verified,capabilities:{...usbCapabilities,...verified,custom_fastboot_sequence:true}}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-sequence-run').textContent,'运行序列');
  assert.equal(h.requests.length,0);
});

test('Prepare joins the USB probe already started by the background scan', async () => {
  const h = harness(new Map(), {isOwner:() => true, canManageFastbootSequences:() => true});
  await openWithoutUSB(h,'normal');
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  h.take('/api/flash-target').resolve({presets:[{id:'recipe',revision:'r1',name:'Inspect',script:'fastboot getvar version'}]}); await drain();
  h.get('fl-sequence-picker').value='recipe'; h.get('fl-sequence-picker').emit('change');
  const target = {...scopedUSB, serial:'', mode:'loader', usb:{port_path:[3,4,2]}};
  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  const original = h.take('/api/flash-target');
  h.get('fl-sequence-run').click();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  assert.equal(h.requests.length,0);
  const verified = {...target,serial:controlledBoard.serial,supported:true};
  original.resolve({target:verified,capabilities:{...usbCapabilities,...verified,custom_fastboot_sequence:true}}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-sequence-run').textContent,'运行序列');
  assert.equal(h.requests.length,0);
});

test('a remaining USB loader reuses its probe and verifies identity after an ambiguous scan', async () => {
  const h = harness(new Map(), {isOwner:() => true});
  const target = {...scopedUSB, serial:'', mode:'loader', usb:{port_path:[3,4,2]}};
  const other = {...target, target_id:'other-usb', target_generation:'other-generation', usb:{port_path:[3,4,3]}};
  const capabilities = {reason:'board-identity-read-required'};
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[target,other]}); await drain();
  for (const candidate of [target, other]) {
    const probe = h.take('/api/flash-target');
    assert.equal(probe.payload.action, undefined);
    assert.equal(probe.payload.target_id, candidate.target_id);
    probe.resolve({target:candidate,capabilities}); await drain();
  }
  h.take('/api/hardware').resolve({actions:[]}); await drain();
  assert.equal(h.requests.length,0);

  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  const read = h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');
  assert.equal(read.payload.target_generation,target.target_generation);
  assert.equal(read.payload.expected_serial,controlledBoard.serial);
});

test('a failed automatic identity read can recover after the same USB port reconnects', async () => {
  const h = harness(new Map(), {isOwner:() => true});
  const target = {...scopedUSB, serial:'', mode:'loader', usb:{port_path:[3,4,2]},
    last_verified_serial:controlledBoard.serial};
  const capabilities = {reason:'board-identity-read-required'};
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities, supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/flash-target').resolve({target,capabilities}); await drain();
  const first = h.take('/api/flash-target');
  assert.equal(first.payload.action,'eeprom-read');
  first.resolve({task:{id:'first-read',state:'failed',error:'USB read failed'}}); await drain();

  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  assert.equal(h.requests.length,0);

  const returned = {...target,target_generation:'reconnected-loader'};
  h.api.refreshUSB();
  h.take('/api/flash-discover').resolve({targets:[returned]}); await drain();
  h.take('/api/flash-target').resolve({target:returned,capabilities}); await drain();
  const read = h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');
  assert.equal(read.payload.target_generation,returned.target_generation);
  assert.equal(read.payload.expected_serial,controlledBoard.serial);
  const verified = {...returned,serial:controlledBoard.serial,supported:true};
  read.resolve({task:{id:'second-read',state:'completed',result:{...verified,operation:'eeprom-read'}}}); await drain();
  h.take('/api/flash-target').resolve({target:verified,capabilities:{...usbCapabilities,...verified}}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.match(h.get('fl-board').textContent,/USB 端口 3\.4\.2/);
  assert.equal(h.requests.length,0);
});

async function nextSequenceAfterLostIdentity(knownPort, otherBoard = '', stagesPayload = false) {
  const confirmations = [];
  const h = harness(new Map(), {isOwner:() => true, canManageFastbootSequences:() => true,
    confirm:message => { confirmations.push(message); return true; }});
  const page = knownPort === 'saved' ? {...controlledBoard, usb_wiring:{flash:{state:'last_verified', path:'3-4.2'}}} : controlledBoard;
  await openWithoutUSB(h, 'normal', controlledDownloadCapabilities, page);
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  const secondScript = stagesPayload ? 'fastboot stage pattern.bin\nfastboot continue' : 'fastboot getvar version';
  const recipes = [{id:'first',revision:'r1',name:'First',script:'fastboot continue'},
    {id:'second',revision:'r2',name:'Second',script:secondScript}];
  h.take('/api/flash-target').resolve({presets:recipes}); await drain();
  const choose = id => { h.get('fl-sequence-picker').value = id; h.get('fl-sequence-picker').emit('change'); };
  choose('first');
  const start = await startControlledDownload(h, 'fl-sequence-run');
  start.resolve({task:controlledDownloadTask(start.payload.request_id)}); await drain();
  const previousPort = {workspace:[3,4,2], companion:[4,2,2]}[knownPort];
  await adoptControlledDownload(h, {...verifiedDownloadCapabilities, custom_fastboot_sequence:true,
    ...(previousPort ? {usb:{port_path:previousPort}} : {})});
  h.get('fl-sequence-run').click();
  const first = h.take('/api/flash-target');
  assert.equal(first.payload.action, 'sequence-run');
  first.resolve({task:{id:'first-run',kind:'flash-inspect',state:'completed',
    flash:{operation:'fastboot-sequence'},result:{steps_completed:1}}}); await drain();
  h.take('/api/flash-events?id=first-run').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-new').textContent, '准备下一轮');
  h.get('fl-new').click();
  const returned = {...scopedUSB, mode:'bootrom', target_generation:'returned-bootrom', usb:{port_path:[3,4,2]},
    ...(knownPort === 'companion' ? {usb_companion_path:[4,2,2]} : {})};
  const other = {...scopedUSB, mode:'loader', serial:otherBoard === 'unverified' ? '' : 'OTHER-BOARD-42', target_id:'other-usb',
    target_generation:'other-scoped-loader', usb:{port_path:[3,4,3]}};
  const targets = otherBoard ? [returned, other] : [returned];
  h.take('/api/flash-discover').resolve({targets}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const rejected = h.take('/api/flash-target');
  assert.equal(rejected.payload.target_generation, returned.target_generation);
  rejected.resolve({error:'USB probe did not verify the selected board serial'}, 409); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'next-round'}}); await drain();
  choose('second');
  assert.equal(h.get('fl-sequence-run').textContent, '准备设备');
  assert.equal(h.get('fl-sequence-run').disabled, false);
  assert.match(h.get('fl-status').textContent, /尚未核实/);
  assert.equal(h.requests.length, 0);

  h.get('fl-sequence-run').click();
  h.take('/api/flash-discover').resolve({targets}); await drain();
  return {h, returned, confirmations};
}

test('the next Fastboot sequence offers board control when there are multiple USB targets and no known wiring', async () => {
  const {h} = await nextSequenceAfterLostIdentity(false, 'unverified');
  const probe = h.take('/api/flash-target');
  assert.equal(probe.payload.target_id, 'other-usb');
  probe.resolve({target:{...scopedUSB,serial:'',mode:'loader',target_id:'other-usb',target_generation:'other-scoped-loader'},
    capabilities:{reason:'board-identity-read-required'}}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'],wiring:{revision:'next-round'}}); await drain();
  assert.equal(h.get('fl-reenter-dialog').open, true);
  assert.equal(h.requests.length, 0);
  h.get('fl-reenter-submit').click(); await drain();
  const next = h.take('/api/task-start');
  assert.equal(next.payload.resolve_flash_target, true);
  assert.equal(next.payload.serial, controlledBoard.serial);
  assert.equal(next.payload.connection_id, controlledBoard.connection_id);
  const fresh = {...scopedUSB, target_generation:'verified-for-next-round'};
  next.resolve({task:controlledDownloadTask(next.payload.request_id, {id:'next-native-download',
    result:{flash_target:fresh}})}); await drain();
  const details = h.take('/api/flash-capabilities?target_id=');
  assert.match(details.url, /target_generation=verified-for-next-round/);
  details.resolve({...verifiedDownloadCapabilities, ...fresh, custom_fastboot_sequence:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(h.get('fl-sequence-run').textContent, '运行序列');
  assert.equal(h.requests.length, 0);
  h.get('fl-sequence-run').click();
  const submitted = h.take('/api/flash-target');
  assert.equal(submitted.payload.id, 'second');
  assert.equal(submitted.payload.target_generation, fresh.target_generation);
});

test('a staged Fastboot diagnostic keeps BootROM when the board can be prepared via its controller', async () => {
  const {h} = await nextSequenceAfterLostIdentity('saved', false, true);
  const wiring = h.take('/api/hardware');
  assert.equal(h.requests.some(request => request.payload?.action === 'eeprom-read'), false);
  wiring.resolve({actions:['enter-download'],wiring:{revision:'next-round'}}); await drain();
  assert.equal(h.get('fl-reenter-dialog').open, true);
  assert.equal(h.requests.length, 0);
});

test('a staged Fastboot diagnostic without board control asks to select the physical BootROM', async () => {
  const {h} = await nextSequenceAfterLostIdentity('saved', false, true);
  h.take('/api/hardware').resolve({actions:[]}); await drain();
  assert.match(h.get('fl-status').textContent, /按实际接线选择 BootROM 设备/);
  assert.equal(h.get('fl-reenter-dialog').open, false);
  assert.equal(h.requests.length, 0);
});

const serialSlotZero = {actions:['reset','enter-download'], wiring:{name:'USB 串口控制器',number:0,revision:'slot-zero'}};

async function preparePairedBootROM() {
  const h = harness(new Map(), {isOwner:() => true, canManageFastbootSequences:() => true});
  const target = {...scopedUSB, target_generation:'paired-bootrom', serial:'', chip:'k3', mode:'bootrom',
    usb:{port_path:[3,4,2]}, usb_link_speed:3, console_link:{state:'linked', serial:controlledBoard.serial}};
  const reply = {target, capabilities:{...target, supported:false, reason:'board-identity-read-required',
    custom_fastboot_sequence:true}};
  const discover = async () => {
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const probe = h.take('/api/flash-target');
    assert.equal(probe.payload.action, undefined);
    assert.equal(probe.payload.target_generation, target.target_generation);
    probe.resolve(reply); await drain();
  };
  h.api.open(controlledBoard);
  h.take('/api/flash-capabilities').resolve({...controlledDownloadCapabilities,supported:false}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  await discover();
  assert.equal(h.get('fl-identity').dataset.required, 'true');
  assert.equal(h.get('fl-board-link').dataset.connected, 'true');
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  h.take('/api/flash-target').resolve({presets:[{id:'diagnostic', revision:'r1', name:'BootROM diagnostic',
    script:'fastboot getvar version\nfastboot stage example.bin\nfastboot continue', files:{'example.bin':'payload'}}]});
  await drain();
  h.get('fl-sequence-picker').value = 'diagnostic'; h.get('fl-sequence-picker').emit('change');
  assert.equal(h.get('fl-sequence-run').textContent, '准备设备');
  assert.match(h.get('fl-sequence-stage').textContent, /当前是 BootROM.*读取板载身份或磁盘会启动临时加载器/);
  h.get('fl-sequence-run').click(); h.get('fl-sequence-run').click();
  await discover();
  const wiring = h.take('/api/hardware');
  const query = new URL(wiring.url, 'https://example.test').searchParams;
  for (const key of ['key','serial','connection_id']) assert.equal(query.get(key), controlledBoard[key]);
  assert.equal(h.get('fl-identity-read').disabled, true);
  assert.equal(h.requests.length, 0);
  return {h, wiring};
}

test('a UART-paired BootROM requires consent and a verified USB receipt before a staged sequence', async () => {
  const {h, wiring} = await preparePairedBootROM();
  wiring.resolve(serialSlotZero); await drain();
  assert.equal(h.get('fl-reenter-dialog').open, true);
  assert.match(h.get('fl-reenter-description').textContent, /重启此板/);
  assert.equal(h.requests.length, 0);
  h.get('fl-reenter-submit').click(); h.get('fl-reenter-submit').click(); await drain();
  const start = h.take('/api/task-start');
  assert.equal(start.payload.resolve_flash_target, true);
  assert.equal(start.payload.wiring_revision, serialSlotZero.wiring.revision);
  assert.equal(start.payload.serial, controlledBoard.serial);
  assert.equal(start.payload.connection_id, controlledBoard.connection_id);
  assert.equal(h.get('fl-identity-read').disabled, true);
  start.resolve({task:controlledDownloadTask(start.payload.request_id)}); await drain();
  await adoptControlledDownload(h, {...verifiedDownloadCapabilities,mode:'bootrom',custom_fastboot_sequence:true});
  assert.equal(h.get('fl-sequence-run').textContent, '运行序列');
  assert.equal(h.requests.length, 0);
});

test('paired BootROM preparation stops on cancellation, late replies and inaccessible control slots', async () => {
  for (const state of ['cancel','closed','denied','changed']) {
    const {h, wiring} = await preparePairedBootROM();
    if (state === 'closed') h.get('flash-dialog').close();
    if (state === 'changed') wiring.resolve({error:'device connection changed'}, 404);
    else wiring.resolve(state === 'denied' ? {...serialSlotZero,actions:[]} : serialSlotZero);
    await drain();
    if (state === 'changed') assert.match(h.get('fl-status').textContent, /读取槽位绑定失败.*设备连接已变化/);
    if (state === 'denied') assert.match(h.get('fl-status').textContent, /已绑定控制槽位.*操作权限/);
    if (state === 'cancel') {
      assert.equal(h.get('fl-reenter-dialog').open, true);
      h.get('fl-reenter-cancel').click(); await drain();
    }
    assert.equal(h.get('fl-reenter-dialog').open, false);
    assert.equal(h.get('fl-sequence-run').textContent, '准备设备');
    assert.equal(h.requests.length, 0);
  }
});

test('the next Fastboot sequence verifies a known or sole returned BootROM without a board-control reset', async () => {
  for (const [knownPort, otherBoard] of [['saved'], ['workspace'], ['companion'], [false], [false, 'verified']]) {
    const {h, returned, confirmations} = await nextSequenceAfterLostIdentity(knownPort, otherBoard);
    const read = h.take('/api/flash-target');
    assert.equal(read.payload.action, 'eeprom-read');
    assert.equal(read.payload.target_generation, returned.target_generation);
    assert.equal(read.payload.expected_serial, controlledBoard.serial);
    const verified = {...returned, target_generation:'verified-loader', mode:'loader', supported:true};
    read.resolve({task:{id:'verified', state:'completed', result:{...verified, operation:'eeprom-read'}}}); await drain();
    h.take('/api/flash-target').resolve({target:verified, capabilities:{...usbCapabilities,...verified,
      custom_fastboot_sequence:true}}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    assert.equal(h.get('fl-reenter-dialog').open, false);
    assert.equal(h.get('fl-sequence-run').textContent, '运行序列');
    assert.equal(h.requests.length, 0);
    h.get('fl-sequence-run').click();
    const run = h.take('/api/flash-target');
    assert.equal(run.payload.id, 'second');
    assert.equal(run.payload.target_generation, verified.target_generation);
    assert.match(confirmations.at(-1), /USB 端口 3\.4\.2 · 下载加载器/);
  }
});

test('Fastboot editor localizes actions and prompts but preserves names and commands', async () => {
  const prompts = [], i18n = {locale:'en', translate:text => '[' + text + ']'};
  const h = harness(new Map(), {i18n, confirm:message => { prompts.push(message); return false; }});
  const target = {...norTarget, mode:'loader',serial:'SN-K3',usb:{port_path:[3,4,3]}};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...capabilities,custom_fastboot_sequence:true}}); await drain();
  const editor = h.get('fl-fastboot-sequence'), picker = h.get('fl-sequence-picker');
  const preset = {id:'read',revision:'r1',name:'设备 关闭',script:'# 设备\nfastboot stage 设备.bin',files:{'设备.bin':'payload'}};
  editor.open = true; editor.emit('toggle');
  h.take('/api/flash-target').resolve({presets:[preset]}); await drain();
  picker.value = preset.id; picker.emit('change');
  assert.equal(picker.getAttribute('data-i18n-ignore'), '');
  assert.equal(picker.textContent, 'New设备 关闭');
  assert.match(editor.textContent, /Name.*ReplaceRemove/);
  const files = h.get('fl-sequence-files-input');
  files.files = [{name:'设备.bin'}]; files.emit('change');
  const alias = editor.children.find(el => el.className === 'log-note').children.at(-1);
  assert.equal(alias.textContent, '设备.bin');
  assert.equal(alias.getAttribute('data-i18n-ignore'), '');
  const remove = () => editor.children.find(el => el.className === 'fl-sequence-footer').children[1].click();
  remove();
  assert.equal(prompts.pop(), '[删除命令序列 ]设备 关闭?');
  h.get('fl-sequence-run').click();
  assert.ok(prompts.pop().endsWith('\n' + preset.name + '\n\n' + preset.script));
  i18n.locale = 'zh-CN'; i18n.translate = text => text;
  picker.emit('change');
  assert.equal(picker.textContent, '新建设备 关闭');
  assert.match(editor.textContent, /名称.*替换移除/);
  remove();
  assert.equal(prompts.pop(), '删除命令序列 设备 关闭？');
  assert.equal(h.requests.length, 0);
});

test('Fastboot uses the original task after the response times out on the selected USB', async () => {
  const h = harness(new Map(), {confirm:() => true});
  const target = {...norTarget, mode:'loader',serial:'SN-K3',usb:{port_path:[3,4,3]}};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...capabilities,custom_fastboot_sequence:true}}); await drain();
  const editor = h.get('fl-fastboot-sequence');
  assert.equal(editor.hidden,false);
  editor.open = true; editor.emit('toggle');
  const list = h.take('/api/flash-target');
  assert.equal(list.payload.action,'sequence-list');
  list.resolve({presets:[{id:'recipe-1',revision:'r1',name:'Verify loader',script:'getvar:version-IC'}]}); await drain();
  h.get('fl-sequence-picker').value = 'recipe-1'; h.get('fl-sequence-picker').emit('change');
  assert.doesNotMatch(editor.textContent, /若序列需要 BootROM/);
  h.get('fl-sequence-script').value = 'fastboot stage example.bin'; h.get('fl-sequence-script').emit('input');
  assert.match(h.get('fl-sequence-stage').textContent, /当前是下载加载器.*重新进入下载模式/);
  h.get('fl-sequence-picker').emit('change');
  h.get('fl-sequence-run').click();
  const submit = h.take('/api/flash-target');
  assert.equal(submit.payload.action,'sequence-run');
  assert.equal(submit.payload.target_id,target.target_id);
  assert.equal(submit.payload.target_generation,target.target_generation);
  assert.equal(submit.payload.id,'recipe-1');
  const task = {id:'sequence-task',kind:'flash-inspect',state:'completed',
    flash:{operation:'fastboot-sequence'},result:{steps_completed:1}};
  submit.resolve({error:'request timeout'},408); await drain();
  assert.equal(h.get('fl-sequence-run').textContent,'查询原任务');
  h.get('fl-sequence-run').click();
  const lookup = h.take('/api/task?request_id=');
  assert.equal(lookup.url, '/api/task?request_id=' + submit.payload.request_id + '&target_id=' + target.target_id);
  lookup.resolve({task}); await drain();
  h.take('/api/flash-events?id=sequence-task').resolve({events:[{
    event:'sequence-step',step:1,command:'getvar:version-IC',step_kind:'command',status:'completed',reply:'spacemit,k3',step_elapsed_ms:4,
  }]}); await drain();
  assert.match(h.get('fl-key-command-list').textContent,/第?步骤 1.*getvar:version-IC.*OKAY.*spacemit,k3/);
});

test('Fastboot refresh preserves a draft when another client updates its saved revision', async () => {
  const h = harness(new Map(), {confirm:() => true});
  const target = {...norTarget, mode:'loader',serial:'SN-K3',usb:{port_path:[3,4,3]}};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:{...capabilities,custom_fastboot_sequence:true}}); await drain();
  const editor = h.get('fl-fastboot-sequence');
  editor.open = true; editor.emit('toggle');
  const preset = {id:'recipe-1',revision:'r1',name:'Verify loader',script:'getvar:version-IC'};
  h.take('/api/flash-target').resolve({presets:[preset]}); await drain();
  h.get('fl-sequence-picker').value = preset.id; h.get('fl-sequence-picker').emit('change');
  const script = h.get('fl-sequence-script');
  script.value = 'getvar:version'; script.emit('input');
  h.get('fl-sequence-refresh').click();
  const revised = {...preset,revision:'r2',script:'getvar:version-bootloader'};
  h.take('/api/flash-target').resolve({presets:[revised]}); await drain();
  assert.equal(h.get('fl-sequence-script').value, 'getvar:version');
  assert.equal(h.get('fl-sequence-run').disabled, true);
  h.get('fl-sequence-load-revision').click();
  assert.equal(h.get('fl-sequence-script').value, revised.script);
  h.get('fl-sequence-run').click();
  const request = h.take('/api/flash-target');
  assert.equal(request.payload.revision, revised.revision);
  request.resolve({task:{id:'latest-sequence-task',kind:'flash-inspect',state:'completed',
    flash:{operation:'fastboot-sequence'},result:{steps_completed:1}}}); await drain();
});

test('unified storage read starts once from full mode and requests system metadata with NOR backup', async () => {
  const h=harness();h.api.open(norTarget);h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:{...capabilities,nor_workspace_supported:true,
    storage_inventory_supported:true,preparable:true,modes:['full','partitions']}});await drain();
  assert.equal(h.get('fl-mode').value,'full');assert.equal(h.get('fl-read-nor').hidden,false);
  assert.equal(h.get('fl-read-nor').textContent,'读取设备存储');
  h.get('fl-read-nor').click();const request=h.take('/api/task-start');assert.equal(request.payload.kind,'nor-backup');
  assert.equal(request.payload.read_system,true);assert.equal('artifact_id' in request.payload,false);
  h.get('fl-read-nor').click();assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
});

const combinedNativeStorage = {...capabilities,supported:true,chip:'k3',nor_workspace_supported:true,
  storage_inventory_versions_supported:true,
  storage_inventory_supported:true,storage_inventory_only:false,storage_inventory_preferred:true,modes:['full','partitions']};

test('ordinary preparation continues directly to preview after a sole verified disk and waits on multiple disks', async () => {
  for (const multiple of [false,true]) {
    const h = harness();
    await openWithoutUSB(h,'normal');
    h.get('fl-cache').click(); h.chooseImage(artifact);
    h.take('/api/image-prepare').resolve({task:{id:'prepared-image',state:'completed'}}); await drain();
    assert.equal(h.get('fl-plan').textContent,'准备设备并核对写入范围');
    await confirmDownload(h,'fl-plan',combinedNativeStorage,{...scopedUSB,mode:'loader'});
    const {payload, resolve} = h.take('/api/task-start');
    assert.equal(payload.inventory_only,true);
    assert.equal(payload.include_versions,undefined);
    const next = {...scopedUSB,mode:'loader',target_generation:'verified-disk-loader'};
    const disks = [{id:'nvme:0',size:128,capacity_verified:true}];
    if (multiple) disks.push({id:'scsi:0',size:256,capacity_verified:true});
    resolve({task:{id:'normal-inventory',kind:'flash',state:'completed',request_id:payload.request_id,
      result:{target_generation:next.target_generation},flash:{operation:'storage-inventory',storage_inventory_only:true,
        storage_inventory:{storages:disks}}}}); await drain();
    h.take('/api/flash-events').resolve({events:[]});
    h.take('/api/flash-discover').resolve({targets:[next]}); await drain();
    h.take('/api/flash-capabilities?target_id=').resolve(combinedNativeStorage); await drain();
    if (multiple) {
      assert.equal(h.get('fl-plan').disabled,true);
      assert.equal(h.get('fl-target-storage').value,'');
      assert.equal(h.requests.length,0);
      const disk = h.get('fl-target-storage'); disk.value='scsi:0'; disk.emit('change');
      h.get('fl-plan').click();
    }
    const preview = h.take('/api/flash-plan');
    assert.equal(preview.payload.target_storage,multiple ? 'scsi:0' : 'nvme:0');
    assert.equal(preview.payload.artifact_id,artifact.id);
    assert.equal(preview.payload.target_generation,next.target_generation);
    assert.equal(h.requests.length,0);
  }
});

async function openCombinedNativeStorage(h, caps = combinedNativeStorage) {
  const target={...norTarget,mode:'loader',chip:'k3'};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({target,capabilities:caps});await drain();
  assert.equal(h.requests.some(request=>request.url==='/api/task-start'),false);
  return target;
}

test('Go full mode lists disks automatically and reads detailed versions on request', async () => {
  for (const action of ['auto','list','versions']) {
    const h=harness();const target=await openCombinedNativeStorage(h);
    if (action === 'auto') {
      h.get('fl-cache').click();
      h.chooseImage({id:'system-image',name:'Debian-K3.tar.gz',size:1024});
    } else {
      assert.equal(h.get('fl-read-nor').textContent,'读取磁盘列表');
      assert.equal(h.get('fl-read-versions').textContent,'读取分区与系统版本');
      h.get(action === 'versions' ? 'fl-read-versions' : 'fl-read-nor').click();
    }
    const {payload}=h.take('/api/task-start');
    assert.equal(payload.kind,'nor-backup');assert.equal(payload.target_id,target.target_id);
    assert.equal(payload.read_system,true);assert.equal(payload.inventory_only,true);
    assert.equal(payload.include_versions,action === 'versions' ? true : undefined);
    assert.equal(h.requests.some(request=>request.url==='/api/task-start'),false);
  }
});

const k3SSD = {id:'nvme:0',size:500*1024**3,capacity_verified:true};
const k3UFS = {id:'scsi:0',size:128*1024**3,capacity_verified:true};
const k3Both = {priority_source:'eeprom:SSD',default_storage:'nvme:0',read_only:true,
  boot_priority_editable:true,storages:[k3UFS,k3SSD]};

async function finishK3Read(h, target, request, inventory, caps = combinedNativeStorage, id='disk-list') {
  assert.equal(request.payload.target_id,target.target_id);
  assert.equal(request.payload.target_generation,target.target_generation);
  assert.equal(request.payload.inventory_only,true);
  request.resolve({task:{id,kind:'flash',state:'completed',request_id:request.payload.request_id,
    result:{target_generation:target.target_generation},flash:{operation:'storage-inventory',storage_inventory_only:true,
      request_serial:target.serial,target_id:target.target_id,native_prepare:'native-storage-inventory-v1',
      include_versions:!!request.payload.include_versions,storage_inventory:inventory}}});await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[target]});await drain();
  if (h.get('fl-identity-field').value === 'boot') {
    // The inventory task can finish before the new USB probe is validated.
    assert.equal(h.get('fl-boot-priority').disabled,true);
  }
  h.take('/api/flash-capabilities?target_id=').resolve(caps);await drain();
}

function noPendingFlash(h) {
  const background = ['/api/devices','/api/control-slots','/api/capabilities'];
  assert.deepEqual(h.requests.map(q=>q.url).filter(url => !background.includes(url)),[]);
}

async function openK3Identity(h, caps) {
  const target={...norTarget,serial:'K3-SAMPLE',usb:{port_path:[2,3]},chip:'k3',mode:'loader',present:true};
  h.api.open(target);h.take('/api/tasks').resolve({tasks:[]});await drain();
  h.take('/api/flash-target').resolve({target,capabilities:caps});await drain();
  h.get('fl-identity').open=true;h.get('fl-identity-read').click();
  const read=h.take('/api/flash-target');
  assert.equal(read.payload.action,'eeprom-read');
  read.resolve({task:{id:'identity',state:'completed',request_id:read.payload.request_id,result:{...target,
    operation:'eeprom-read',mac:'02:ab:cd:ef:00:11',priority_source:'eeprom:SSD'}}});await drain();
  assert.match(h.get('fl-identity-current').textContent,/NOR 第二级启动介质.*SSD/);
  noPendingFlash(h);
  return target;
}

test('K3 rechecks an already paired board after the identity read changes USB generation', async () => {
  for (const mismatch of [false,true]) {
    const h=harness(), caps={...combinedNativeStorage,eeprom_identity_supported:true,eeprom_identity_write_supported:true};
    const target={...norTarget,serial:'K3-SAMPLE',usb:{port_path:[2,3]},chip:'k3',mode:'bootrom',present:true};
    h.api.open(target); h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target,capabilities:caps}); await drain();
    h.get('fl-identity').open=true;h.get('fl-identity-read').click();
    const read=h.take('/api/flash-target'), loader={...target,target_generation:'new-loader',usb:{port_path:[3,4]},mode:'loader'};
    read.resolve({task:{id:'moved',state:'completed',request_id:read.payload.request_id,result:{...loader,operation:'eeprom-read',
      mac:'02:ab:cd:ef:00:11',priority_source:'eeprom:SSD',previous_usb_endpoint:'2.3',previous_target_generation:target.target_generation}}});
    await drain();
    const check=h.take('/api/flash-target');
    assert.equal(check.payload.target_generation,loader.target_generation);
    check.resolve({target:mismatch ? {...loader,serial:'OTHER-SAMPLE'} : loader,capabilities:caps});await drain();
    if (mismatch) {
      assert.equal(h.get('fl-identity-save').disabled,true);
      assert.doesNotMatch(h.get('fl-identity-field').textContent,/NOR 第二级启动介质/);
    } else {
      assert.match(h.get('fl-identity-field').textContent,/NOR 第二级启动介质/);
      h.get('fl-identity-field').value='boot'; h.get('fl-identity-field').emit('change');
      assert.equal(h.take('/api/task-start').payload.target_generation,loader.target_generation);
    }
    noPendingFlash(h);
  }
});

test('K3 edits the second boot medium beside serial and MAC, using just the verified disk receipt', async () => {
  for (const owner of [true,false]) {
    const h=harness(null,{isOwner:()=>owner}), caps={...combinedNativeStorage,eeprom_identity_write_supported:owner};
    const target=await openK3Identity(h,caps);
    const field=h.get('fl-identity-field');
    assert.match(field.textContent,/NOR 第二级启动介质/);
    assert.equal(field.textContent.includes('板卡序列号'),owner);
    assert.equal(field.textContent.includes('以太网基础 MAC'),owner);
    field.value='boot';field.emit('change');
    const list=h.take('/api/task-start');
    assert.equal(list.payload.include_versions,undefined);
    assert.equal(h.get('fl-identity-save').disabled,true);
    await finishK3Read(h,target,list,k3Both,caps);
    assert.equal(h.get('fl-identity-boot').hidden,false);
    assert.equal(h.get('fl-boot-priority').value,'SSD');
    assert.equal(h.get('fl-boot-save').disabled,true);
    h.get('fl-boot-priority').value='UFS';h.get('fl-boot-priority').emit('change');
    h.get('fl-identity-save').click();
    noPendingFlash(h);
    h.get('fl-boot-save').click();h.get('fl-boot-save').click();
    const save=h.take('/api/flash-selection');noPendingFlash(h);
    assert.equal(save.payload.action,'boot-priority');assert.equal(save.payload.id,'disk-list');
    assert.equal(save.payload.expected,'SSD');assert.equal(save.payload.value,'UFS');
    assert.equal(save.payload.target_generation,target.target_generation);
    save.resolve({error:'pending'},owner ? 503 : 408);await drain();
    assert.equal(h.get('fl-identity-boot').hidden,false);
    assert.equal(h.get('fl-boot-save').textContent,'查询原修改任务');
    h.get('fl-boot-save').click();
    const lookupPath='/api/task?request_id='+save.payload.request_id;
    h.take(lookupPath).resolve({error:'not found yet'},404);await drain();
    assert.equal(h.get('fl-boot-save').textContent,'查询原修改任务');
    h.get('fl-boot-save').click();
    const lookup=h.take(lookupPath);noPendingFlash(h);
    lookup.resolve({task:{id:'saved-priority',kind:'flash',state:'completed',
      result:{target_generation:target.target_generation},flash:{operation:'boot-priority',
        native_priority:'native-boot-priority-v1',source_inventory_task_id:'disk-list',target_id:target.target_id,
        boot_priority_change:{state:'completed',verify_result:'verified'},
        storage_inventory:{...k3Both,priority_source:'eeprom:UFS',default_storage:'scsi:0'}}}});
    await drain();h.take('/api/flash-events').resolve({events:[]});
    h.take('/api/flash-discover').resolve({targets:[target]});await drain();
    h.take('/api/flash-capabilities?').resolve(caps);await drain();
    assert.match(h.get('fl-boot-status').textContent,/已回读校验/);
    assert.equal(h.get('fl-target-storage').value,'scsi:0');
    assert.equal(h.get('fl-identity-save').disabled,true);
    assert.equal(h.get('fl-boot-save').disabled,true);
    noPendingFlash(h);
  }
});

test('K3 identity never turns old capability or read-only inventory into boot write access', async () => {
  for (const access of ['old','read-only','unsupported']) {
    const h=harness(null,{isOwner:()=>true}),caps={...combinedNativeStorage,storage_inventory_preferred:access==='unsupported',
      storage_inventory_only:access==='read-only',nor_workspace_supported:access!=='read-only'};
    const target=await openK3Identity(h,caps);
    const field=h.get('fl-identity-field');
    assert.equal(field.textContent.includes('NOR 第二级启动介质'),access==='unsupported');
    field.value='boot';field.emit('change');
    if (access==='unsupported') await finishK3Read(h,target,h.take('/api/task-start'),{...k3Both,boot_priority_editable:false},caps);
    h.get('fl-boot-save').click();
    noPendingFlash(h);
  }
});

test('K3 preview checks the live disk even while the board identity panel is open', async () => {
  for (const [inventory, choice] of [
    [k3Both,'nvme:0'],
    [{...k3Both,priority_source:'eeprom:UFS',default_storage:'scsi:0'},'scsi:0'],
    [{...k3Both,priority_source:'eeprom:MMC',default_storage:'mmc:1',storages:[k3SSD,{...k3UFS,id:'mmc:1'}]},'mmc:1'],
    [{...k3Both,storages:[k3UFS],default_storage:'scsi:0'},''],
    [{...k3Both,storages:[k3SSD,{...k3SSD,id:'nvme:1'}]},''],
    [{...k3Both,storages:[k3UFS,{...k3SSD,capacity_verified:false}]},''],
    [{...k3Both,default_storage:'scsi:0'},''],
    [{...k3Both,priority_source:'eeprom-unavailable'},''],
    [{...k3Both,priority_source:'ram-policy',storages:[k3SSD]},'nvme:0'],
  ]) {
    const h=harness(), target=await openCombinedNativeStorage(h);
    h.get('fl-identity').open=true;h.get('fl-identity').hidden=false;
    h.get('fl-cache').click();h.chooseImage(artifact);
    await drain();
    assert.equal(h.requests.length,0);
    h.get('fl-plan').click();
    const read=h.take('/api/task-start');
    assert.equal(read.payload.include_versions,undefined);
    await finishK3Read(h,target,read,inventory);
    assert.equal(h.get('fl-target-storage').value,choice,JSON.stringify(inventory));
    if (choice) {
      const preview=h.take('/api/flash-plan');
      assert.equal(preview.payload.target_storage,choice);
      assert.equal(preview.payload.target_generation,target.target_generation);
    } else assert.equal(h.get('fl-plan').disabled,true);
    assert.equal(h.requests.length,0);
  }
});

test('K3 URL selection checks the live boot preference and never substitutes another disk after a manual choice', async () => {
  const target={...scopedUSB,chip:'k3',mode:'loader'};
  const caps={...usbCapabilities,...combinedNativeStorage,...target};
  for (const [storages,chosen] of [
    [[k3SSD,k3UFS],'scsi:0'],
    [[k3SSD],''],
    [[k3SSD,{...k3UFS,size:k3UFS.size*2}],''],
  ]) {
    const h=harness();
    h.api.open(target,null,false,'fast');
    h.take('/api/tasks').resolve({tasks:[]});await drain();
    h.take('/api/flash-target').resolve({target,capabilities:caps});await drain();
    const url=h.get('fl-fast-url');url.value='https://images.example/os.tar.gz';url.emit('input');
    async function complete(id, inventory) {
      const q=h.take('/api/task-start');
      assert.equal(q.payload.inventory_only,true);
      q.resolve({task:{id,kind:'flash',state:'completed',request_id:q.payload.request_id,
        result:{target_generation:target.target_generation},flash:{target_id:target.target_id,
          operation:'storage-inventory',storage_inventory:inventory}}});await drain();
      h.take('/api/flash-events').resolve({events:[]});
      h.take('/api/flash-discover').resolve({targets:[target]});await drain();
      h.take('/api/tasks').resolve({tasks:[]});await drain();
      noPendingFlash(h);
    }
    h.get('fl-fast-start').click();
    await complete('list',k3Both);
    const disk=h.get('fl-fast-storage');
    assert.equal(disk.value,'nvme:0');
    disk.value='scsi:0';disk.emit('change');
    h.get('fl-fast-read-disks').click();
    await complete('again',{...k3Both,storages});
    assert.equal(disk.value,chosen);
    assert.equal(h.get('fl-fast-start').disabled,!chosen);
  }
});

test('K3 preview matches the SSD for both embedded and separate NOR without starting a write', async () => {
  for (const separate of [false,true]) {
    const caps={...combinedNativeStorage,image_preparation_supported:!separate};
    const h=harness(), target=await openCombinedNativeStorage(h,caps);
    h.get('fl-identity').open=true; h.get('fl-identity').hidden=false;
    const fw={id:'fixture-fw',name:'Debian-13-Firmware-K3.tar.gz',size:100,sha256:'b'.repeat(64)};
    const os=separate ? {id:'fixture-os',name:'Debian-13-GNOME-K3.tar.gz',size:200,sha256:'c'.repeat(64),firmware:fw}
      : {id:'fixture-mixed',name:'Builder-K3.tar.gz',size:200};
    h.get('fl-cache').click(); h.chooseImage(os); await drain();
    if (!separate) {
      const catalogue=[
        {name:'partition_4M.json',format:'mtd',selected:true,partitions:[{name:'bootinfo',offset:0,size:1024,payload:'factory/bootinfo_spinor.bin',available:true}]},
        {name:'partition_universal.json',format:'gpt',selected:true,partitions:[{name:'bootfs',offset:4096,size:8192,payload:'bootfs.ext4',available:true}]},
      ];
      h.take('/api/image-prepare').resolve({task:{id:'prepared',state:'completed',result:{preparation:{catalogue}}}});await drain();
      assert.match(h.get('fl-firmware').textContent,/partition_4M.json/);
      assert.equal(h.get('fl-firmware').disabled,false);
      h.get('fl-firmware').value='table:partition_4M.json'; h.get('fl-firmware').emit('change');
      assert.equal(h.get('fl-firmware').value,'table:partition_4M.json');
    }
    h.get('fl-plan').click();
    const read=h.take('/api/task-start'); assert.equal(read.payload.include_versions,undefined);
    await finishK3Read(h,target,read,k3Both,caps);
    const preview=h.take('/api/flash-plan');
    assert.equal(preview.payload.target_storage,'nvme:0');
    assert.equal(preview.payload.artifact_id,os.id);
    assert.equal(preview.payload.firmware_artifact_id,separate ? fw.id : undefined);
    assert.equal(preview.payload.firmware_table,separate ? undefined : 'partition_4M.json');
    preview.resolve({plan:{id:'preview',ready:true,physical_storage:'nvme:0',writes:[
      {component:'Firmware',storage:'NOR',partition:'fsbl',size:100},
      {component:'OS',storage:'nvme:0',partition:'bootfs',size:200}]}});
    await drain();
    assert.match(h.get('fl-preview').textContent,/nvme:0.*按启动介质匹配/);
    noPendingFlash(h);
  }
});

test('K3 does not repoint a manual override when the disk is lost or its capacity changes', async () => {
  for (const storages of [[k3SSD],[k3SSD,{...k3UFS,size:k3UFS.size*2}]]) {
    const h=harness(), target=await openCombinedNativeStorage(h);
    h.get('fl-cache').click(); h.chooseImage(artifact); await drain();
    await finishK3Read(h,target,h.take('/api/task-start'),k3Both);
    const disk=h.get('fl-target-storage');
    disk.value='scsi:0';disk.emit('change');
    h.get('fl-read-versions').click();
    await finishK3Read(h,target,h.take('/api/task-start'),{...k3Both,storages},combinedNativeStorage,'fresh');
    assert.equal(h.get('fl-target-storage').value,'');
    assert.equal(h.get('fl-plan').disabled,true);
    h.get('fl-target-storage').value='nvme:0'; h.get('fl-target-storage').emit('change');
    assert.equal(h.get('fl-plan').disabled,false);
    noPendingFlash(h);
  }
});

test('K3 shows no detailed read action without an advertised version capability', async () => {
  const h=harness();
  await openCombinedNativeStorage(h,{...combinedNativeStorage,storage_inventory_versions_supported:undefined});
  assert.equal(h.get('fl-read-versions').hidden,true);
  noPendingFlash(h);
});

test('K3 keeps a deliberate disk override across version reads and distinguishes the file from its banner', async () => {
  const h=harness(), target=await openCombinedNativeStorage(h);
  h.get('fl-cache').click();h.chooseImage(artifact);
  await drain();
  await finishK3Read(h,target,h.take('/api/task-start'),k3Both);
  const disk=h.get('fl-target-storage');
  assert.equal(disk.value,'nvme:0');
  disk.value='scsi:0';disk.emit('change');
  h.get('fl-read-versions').click();
  const detailed=h.take('/api/task-start');assert.equal(detailed.payload.include_versions,true);
  const partitions=[
    {name:'ESP',size:4096,offset:4096,content:{filesystem:{type:'fat16',label:'ESP',empty:true},version_state:'no-version-files'}},
    {name:'bootfs',size:4096,offset:8192,content:{filesystem:{type:'ext4'},boot:{kernel_files:['/vmlinuz-6.18.9-generic']},version_state:'no-version-files'}},
  ];
  await finishK3Read(h,target,detailed,{...k3Both,storages:[{...k3SSD,partitions},k3UFS]},combinedNativeStorage,'details');
  assert.match(h.get('fl-system-parts').textContent,/ESP 为空/);
  assert.match(h.get('fl-system-parts').textContent,/内核文件.*vmlinuz-6.18.9-generic/);
  assert.doesNotMatch(h.get('fl-system-parts').textContent,/Linux 6.18.9|未找到版本文件/);
  assert.equal(h.get('fl-target-storage').value,'scsi:0');
  h.get('fl-plan').click();
  const manual=h.take('/api/flash-plan');
  assert.equal(manual.payload.target_storage,'scsi:0');
  manual.resolve({plan:{id:'manual',ready:true,physical_storage:'scsi:0',writes:[{storage:'scsi:0',partition:'rootfs',size:1024}]}});
  await drain();
  assert.match(h.get('fl-preview').textContent,/scsi:0.*手动选择/);
});

test('Go partition and NOR-only workflows keep the NOR workspace and do not offer the boot editor', async () => {
  for (const partitions of [true,false]) {
    const h=harness();const target=await openCombinedNativeStorage(h);
    if (partitions) {
      h.get('fl-mode').value='partitions';h.get('fl-mode').emit('change');
    } else {
      h.get('fl-cache').click();
      h.chooseImage({id:'nor-firmware',name:'Debian-K3-Firmware-2.tar.gz',size:1024});
    }
    const backup=h.take('/api/task-start');
    assert.equal(backup.payload.kind,'nor-backup');assert.equal(backup.payload.target_id,target.target_id);
    assert.equal(backup.payload.read_system,true);
    assert.equal('inventory_only' in backup.payload,false);assert.equal('include_versions' in backup.payload,false);
    backup.resolve({task:{...norReady,flash:{...norReady.flash,operation:'nor-workspace',native_execute:'native-ready-flash-v1',
      storage_inventory:{storages:[],boot_priority_editable:true,priority_source:'eeprom:UFS'}}}});await drain();
    assert.equal(h.get('fl-boot-config').hidden,true);assert.equal(h.get('fl-boot-save').disabled,true);
    h.get('fl-boot-save').click();assert.equal(h.requests.some(request=>request.url==='/api/flash-selection'),false);
  }
});

test('read-only storage uses the prepared USB generation without re-probing or enabling writes', async () => {
  const h = harness();
  h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const readOnly = {...capabilities, supported:false, nor_workspace_supported:false,
    storage_inventory_supported:true, storage_inventory_only:true, modes:[], artifacts:[]};
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:readOnly}); await drain();
  assert.equal(h.get('fl-read-nor').disabled,false);
  h.get('fl-read-nor').click();
  const request = h.take('/api/task-start');
  assert.equal(request.payload.kind,'nor-backup');
  assert.equal(request.payload.read_system,true);
  assert.equal(request.payload.inventory_only,true);
  assert.equal(request.payload.include_versions,true);
  const replacement = {...norTarget,target_generation:'prepared-read-only-generation'};
  request.resolve({task:{id:'read-only-inventory',kind:'flash',state:'completed',request_id:request.payload.request_id,
    result:{target_generation:replacement.target_generation},
    flash:{operation:'storage-inventory',storage_inventory_only:true,
      storage_inventory:{storages:[{id:'nvme:0',size:200,capacity_verified:true}],read_only:true}}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[replacement]}); await drain();
  const readback = h.take('/api/flash-capabilities?');
  assert.equal(new URL(readback.url, 'https://decklab.example').searchParams.get('target_generation'),
    replacement.target_generation);
  assert.equal(readback.payload,undefined);
  readback.resolve({...readOnly,storage_inventory_only:false}); await drain();
  assert.equal(h.get('fl-plan').disabled,true);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-target'),false);
});

test('late read-only inventory capabilities cannot replace another board workspace', async () => {
  const h = harness();
  const original = {...norTarget, serial:'FIXTURE-ORIGINAL'};
  const attached = {...original, target_generation:'prepared-inventory-generation'};
  const receipt = {id:'old-inventory', kind:'flash', state:'completed',
    result:{target_generation:attached.target_generation},
    flash:{operation:'storage-inventory', storage_inventory_only:true,
      storage_inventory:{storages:[{id:'nvme:0', size:200, capacity_verified:true}]}}};
  h.api.open(original, receipt); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[attached]}); await drain();
  const lookup = h.take('/api/flash-capabilities?');
  assert.equal(new URL(lookup.url, 'https://example.test').searchParams.get('target_generation'), attached.target_generation);

  const next = {...scopedUSB, label:'Different download device'};
  h.api.open(next, null, false, 'fast');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:next, capabilities:usbCapabilities}); await drain();
  const before = [h.get('fl-status').textContent, h.get('fl-board').textContent];
  lookup.resolve({supported:false}); await drain();
  assert.deepEqual([h.get('fl-status').textContent, h.get('fl-board').textContent], before);
  assert.equal(h.get('fl-fast-url').disabled, false);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start' || entry.url === '/api/flash-stream'), false);
});

test('a new read on the same board supersedes the previous inventory reattachment', async () => {
  const h = harness();
  const target = {...norTarget, serial:'FIXTURE-BOARD'};
  const reattached = {...target, target_generation:'prepared-inventory-generation'};
  const readOnly = {...capabilities, supported:false, nor_workspace_supported:false,
    storage_inventory_supported:true, storage_inventory_only:true, modes:[], artifacts:[]};
  h.api.open(target);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:readOnly}); await drain();
  h.get('fl-read-nor').click();
  const first = h.take('/api/task-start');
  first.resolve({task:{id:'old-read', kind:'flash', state:'completed', request_id:first.payload.request_id,
    result:{target_generation:reattached.target_generation},
    flash:{operation:'storage-inventory', storage_inventory_only:true, storage_inventory:{storages:[]}}}});
  await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[reattached]}); await drain();
  const oldReadback = h.take('/api/flash-capabilities?');

  h.get('fl-read-nor').click();
  const second = h.take('/api/task-start');
  assert.notEqual(second.payload.request_id, first.payload.request_id);
  const pending = h.get('fl-status').textContent;
  oldReadback.resolve({...readOnly,storage_inventory_only:false}); await drain();
  assert.equal(h.get('fl-status').textContent, pending);
  assert.equal(h.get('fl-read-nor').disabled, true);
  second.resolve({task:{id:'new-read', kind:'flash', state:'running', request_id:second.payload.request_id,
    flash:{operation:'storage-inventory', write_result:'not-started'}}}); await drain();
  assert.match(h.get('fl-task-id').textContent, /new-read/);
});

const k1BootInventory = {...capabilities, chip:'k1', storages:[], preparable:true, bootrom_preview_supported:true,
  storage_inventory_supported:true, storage_inventory_versions_supported:false, nor_workspace_supported:true};

const k1List = {inventory_scope:'physical', default_storage:'', read_only:true, versions_supported:false, storages:[
  {id:'mmc:2', media_type:'emmc', capacity_verified:false, capacity_source:'mmc-info', size:31245885440,
    partitions:[{name:'emmc-esp', offset:1048576, size:67108864}]},
  {id:'nvme:0', media_type:'nvme', capacity_verified:true, capacity_source:'block-count', size:128 * 2 ** 30,
    partitions:[]}]};
const k1Active = {inventory_scope:'active', default_storage:'active', read_only:true, versions_supported:false, storages:[
  {id:'active', capacity_verified:false, capacity_source:'gpt-header', size:1073741824,
    partitions:[{name:'rootfs', offset:1048576, size:67108864}]}]};

const k1ExactList = {...k1List, storages:k1List.storages.map(disk => ({...disk, sector_size:512,
  capacity_verified:true, capacity_source:'block-count'}))};

async function prepareK1URL(h, selectable = false, media = ['system']) {
  const nor = media.includes('nor'), system = media.includes('system');
  const target = {...streamBootrom, chip:'k1'};
  const caps = {...streamBootromCaps, ...target, preparable:true, stream_active_only:!selectable, k1_disk_write:selectable,
    ...(nor ? {stream_nor_supported:true} : {}),
    storage_inventory_preferred:selectable, storage_inventory_scope:'physical'};
  h.api.open(target, null, false, 'fast');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities:caps}); await drain();
  assert.equal(h.get('fl-fast-disk-tools').open, selectable);
  assert.equal(h.get('fl-fast-tools-summary').textContent, '存储详情');
  assert.equal(h.get('fl-fast-nor-field').hidden, !nor);
  assert.equal(h.get('fl-fast-manual-disks').hidden, true);
  assert.match(h.get('fl-status').textContent, /准备刷机环境.*读取磁盘列表/);
  const url = h.get('fl-fast-url'), start = h.get('fl-fast-start');
  url.value = system ? 'https://images.example.test/os-k1.tar.gz' : 'https://images.example.test/Debian-13-Firmware-K1-v1.tar.gz';
  url.emit('input');
  if (nor && system) { h.get('fl-fast-nor').checked = true; h.get('fl-fast-nor').emit('change'); }
  assert.equal(h.get('fl-fast-nor').checked,nor);
  assert.equal(h.get('fl-fast-system').checked,system);
  h.get('fl-fast-verify-archive').checked = true; h.get('fl-fast-verify-archive').emit('change');
  assert.equal(start.textContent, '准备刷机环境');
  assert.equal(start.disabled, false);
  start.click(); start.click();
  const request = h.take('/api/flash-stream');
  assert.equal(request.payload.prepare_only, true);
  assert.equal(request.payload.target_generation, target.target_generation);
  assert.equal(request.payload.binding_revision, caps.binding_revision);
  assert.equal(request.payload.system_storage, 'auto');
  assert.deepEqual(request.payload.media, media);
  assert.equal(request.payload.verify_archive, true);
  assert.ok(!h.requests.some(r => r.url === '/api/flash-stream' || r.url === '/api/task-start'));
  const ready = streamPreparation(request);
  Object.assign(ready.flash, {bootrom_chip:'k1', prepared_loader_observed:true, storage_inventory:k1List, stream_options:{media}});
  ready.result.stream_preparation.system_storage = 'active';
  if (selectable) {
    Object.assign(ready.flash, {prepared_k1_disk_loader:true, prepared_system_storage:'mmc:2',
      storage_inventory:{...k1ExactList, storages:k1ExactList.storages.slice(0, 1)}});
    ready.result.stream_preparation.system_storage = 'mmc:2';
  }
  if (!system) {
    delete ready.flash.storage_inventory;
    delete ready.flash.prepared_system_storage;
    ready.result.stream_preparation.system_storage = 'auto';
  }
  return {request, ready, loader:{...streamLoader, chip:'k1'}, caps};
}

test('K1 restores only the original NOR selection and requires disk evidence only for a mixed stream', async () => {
  for (const media of [['nor'], ['system','nor']]) {
    const storage = new Map(), h = harness(storage), system = media.includes('system');
    const {request, ready, loader} = await prepareK1URL(h,true,media);
    request.resolve({task:ready},202); await drain();
    const reopened = harness(new Map(storage));
    reopened.api.open(loader,null,false,'fast');
    reopened.take('/api/task?request_id=').resolve({task:ready}); await drain();
    for (const page of [h,reopened]) {
      assert.equal(page.get('fl-fast-start').textContent,'确认覆盖并刷写');
      assert.equal(page.get('fl-fast-nor-field').hidden,false);
      assert.equal(page.get('fl-fast-nor').checked,true);
      assert.equal(page.get('fl-fast-nor').disabled,true);
      assert.equal(page.get('fl-fast-system').checked,system);
    }
    reopened.get('fl-fast-start').click();
    const confirmation = reopened.take('/api/flash-stream').payload;
    assert.deepEqual(confirmation.media,media);
    assert.equal(confirmation.system_storage,system ? 'mmc:2' : 'auto');
    assert.equal(confirmation.prepared_stream_from,ready.id);
    assert.equal(confirmation.target_generation,loader.target_generation);
    for (const mutate of [
      t => { t.flash.stream_options.media = ['system']; },
      t => { delete t.flash.prepared_k1_disk_loader; },
      t => { t.result.stream_preparation.system_storage = 'active'; },
      t => { if (system) delete t.flash.storage_inventory; else t.flash.storage_inventory = k1List; },
    ]) {
      const next = harness(new Map());
      const original = await prepareK1URL(next,true,media);
      mutate(original.ready);
      original.request.resolve({task:original.ready},202); await drain();
      const start = next.get('fl-fast-start');
      assert.ok(start.disabled || start.hidden || start.textContent !== '确认覆盖并刷写', String(mutate));
      start.click();
      assert.ok(!next.requests.some(r => r.url === '/api/flash-stream' && !r.payload.prepare_only));
    }
  }
});

test('K1 URL confirmation stays bound to the verified physical device after refresh', async () => {
  const storage = new Map(), h = harness(storage);
  const {request, ready, loader} = await prepareK1URL(h, true);
  request.resolve({task:ready}, 202); await drain();
  const reopened = harness(new Map(storage));
  reopened.api.open(loader, null, false, 'fast');
  reopened.take('/api/task?request_id=').resolve({task:ready}); await drain();
  for (const page of [h, reopened]) {
    assert.equal(page.get('fl-fast-storage').value, 'mmc:2');
    assert.equal(page.get('fl-fast-storage').disabled, true);
    assert.equal(page.get('fl-fast-nor-field').hidden, true);
    assert.equal(page.get('fl-storage-details').open, true);
    assert.match(page.get('fl-system-origin').textContent, /核对本次写入/);
    assert.equal(page.get('fl-fast-start').textContent, '确认覆盖并刷写');
  }
  reopened.get('fl-fast-start').click();
  const confirmed = reopened.take('/api/flash-stream').payload;
  assert.equal(confirmed.prepared_stream_from, ready.id);
  assert.equal(confirmed.target_generation, loader.target_generation);
  assert.equal(confirmed.system_storage, 'mmc:2');
  for (const mutate of [
    t => { delete t.flash.prepared_k1_disk_loader; },
    t => { t.result.stream_preparation.system_storage = 'active'; },
    t => { t.result.stream_preparation.system_storage = 'nvme:0'; },
    t => { t.flash.prepared_system_storage = 'nvme:0'; },
    t => { t.flash.storage_inventory = k1List; },
  ]) {
    const next = harness(new Map());
    const original = await prepareK1URL(next, true);
    mutate(original.ready);
    original.request.resolve({task:original.ready}, 202); await drain();
    const start = next.get('fl-fast-start');
    assert.ok(start.disabled || start.hidden || start.textContent !== '确认覆盖并刷写', String(mutate));
    start.click();
    assert.ok(!next.requests.some(r => r.url === '/api/flash-stream' && !r.payload.prepare_only));
  }
});

test('K1 BootROM URL preparation shows physical disks for review and refresh confirms only the active system', async () => {
  const storage = new Map(), h = harness(storage);
  const {request, ready, loader, caps} = await prepareK1URL(h);
  request.resolve({task:ready}, 202); await drain();
  const reopened = harness(new Map(storage));
  reopened.api.open(loader, null, false, 'fast');
  reopened.take('/api/task?request_id=').resolve({task:ready}); await drain();
  assert.equal(reopened.get('fl-fast-nor-field').hidden, true);
  assert.equal(reopened.get('fl-fast-manual-disks').hidden, true);
  assert.equal(reopened.get('fl-fast-storage').value, 'active');
  assert.equal(reopened.get('fl-fast-storage').disabled, true);
  if (reopened.requests.some(r => r.url.startsWith('/api/flash-capabilities?'))) {
    reopened.take('/api/flash-capabilities?').resolve({...caps, ...loader, stream_prepare_only:false});
    await drain();
  }
  for (const page of [h, reopened]) {
    assert.match(page.get('fl-board').textContent, /loader/);
    assert.doesNotMatch(page.get('fl-usb-hint').textContent, /BootROM/);
    assert.equal(page.get('fl-fast-start').textContent, '确认覆盖并刷写');
    assert.equal(page.get('fl-fast-start').disabled, false);
    assert.equal(page.get('fl-fast-url').value, request.payload.url);
    assert.equal(page.get('fl-fast-url').disabled, true);
    assert.equal(page.get('fl-fast-storage').disabled, true);
    assert.equal(page.get('fl-fast-storage').value, 'active');
    assert.equal(page.get('fl-fast-nor-field').hidden, true);
    assert.equal(page.get('fl-fast-manual-disks').hidden, true);
    assert.equal(page.get('fl-fast-tools-summary').textContent, '存储详情');
    assert.equal(page.get('fl-storage-details').hidden, false);
    assert.match(page.get('fl-fast-storage').textContent, /当前系统盘/);
    assert.doesNotMatch(page.get('fl-fast-storage').textContent, /mmc:2|nvme:0/);
    assert.equal(page.get('fl-storage-details').open, true);
    assert.match(page.get('fl-system-origin').textContent, /仅供查看/);
    assert.match(page.get('fl-system-parts').textContent, /mmc:2.*nvme:0/s);
    assert.ok(!page.requests.some(r => r.url === '/api/flash-stream' || r.url === '/api/task-start'));
  }
  reopened.get('fl-fast-start').click(); reopened.get('fl-fast-start').click();
  const confirmed = reopened.take('/api/flash-stream');
  assert.equal(confirmed.payload.prepared_stream_from, ready.id);
  assert.equal(confirmed.payload.target_generation, loader.target_generation);
  assert.equal(confirmed.payload.serial, loader.serial);
  assert.equal(confirmed.payload.verify_archive, true);
  assert.equal(confirmed.payload.system_storage, 'active');
  assert.deepEqual(confirmed.payload.media, ['system']);
  assert.ok(!reopened.requests.some(r => r.url === '/api/flash-stream'));
});

test('K1 URL preparation cannot restore an unverified loader, missing evidence or a physical or NOR override', async () => {
  for (const mutate of [
    t => { t.flash.target_id = 'f'.repeat(24); },
    t => { t.flash.request_serial = 'OTHER-SIM'; },
    t => { t.flash.prepared_loader_observed = false; },
    t => { delete t.flash.storage_inventory; },
    t => { t.flash.storage_inventory = k1Active; },
    t => { t.result.stream_preparation.system_storage = 'mmc:2'; },
    t => { t.result.stream_preparation.media = ['system','nor']; },
  ]) {
    const h = harness(new Map());
    const {request, ready} = await prepareK1URL(h);
    mutate(ready);
    request.resolve({task:ready}, 202); await drain();
    const start = h.get('fl-fast-start');
    assert.ok(start.disabled || start.hidden || start.textContent !== '确认覆盖并刷写');
    start.click();
    assert.ok(!h.requests.some(r => r.url === '/api/flash-stream' && r.payload.prepare_only !== true));
  }
});

for (const inventory of [k1Active, k1List, {...k1List, storages:k1List.storages.slice(1), unresponsive_slots:['mmc:2']}, {...k1List, storages:[]}]) {
  const count = inventory.storages.length;
  const label = inventory.inventory_scope === 'active' ? 'the active GPT' : count + (count === 1 ? ' physical disk' : ' physical disks');
  test('K1 reads ' + label + ' without an image or a change of write target', () => checkK1Disks(inventory));
}

test('K1 full preview only continues on one verified disk after the built-in loader handoff', () => checkDiskHandoff('k1'));
test('K3 full preview only continues on one verified match after the built-in loader handoff', () => checkDiskHandoff('k3'));
async function checkDiskHandoff(chip) {
  const k1 = chip === 'k1';
  const target = {...norTarget, serial:'SIM-'+chip, chip, mode:'bootrom', supported:true};
  const loader = {...target, mode:'loader', target_generation:'fresh-'+chip+'-loader'};
  const disk = k1 ? k1ExactList.storages[0] : k3SSD;
  const boot = k1 ? k1BootInventory : {...combinedNativeStorage,preparable:true,bootrom_preview_supported:true,storages:[]};
  for (const scenario of ['single','multiple','uncertain','stale','lost','old','image','changed']) {
    const h = harness();
    const scope = {storage_inventory_preferred:k1 || scenario !== 'old',loader_sources:['builtin','image'],
      ...(k1 ? {storage_inventory_scope:'physical',k1_disk_write:scenario !== 'old'} : {})};
    const file = {...artifact, name:'Debian-'+chip.toUpperCase()+'.tar.gz'};
    h.api.open({...target});
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-capabilities?target_id=').resolve({...boot, ...target, ...scope, artifacts:[file]}); await drain();
    h.get('fl-artifact').value = file.id; h.get('fl-artifact').emit('change'); await drain();
    const source = h.get('fl-loader-source');
    if (scenario === 'image') { source.value = 'image';source.emit('change'); }
    assert.equal(source.value,scenario === 'image' ? 'image' : 'builtin');
    assert.ok(!h.requests.some(r => r.url === '/api/task-start'));
    const submit = h.get('fl-plan');
    assert.equal(submit.disabled,false);
    submit.click(); await drain();
    if (scenario === 'old' || scenario === 'image') {
      const {payload} = h.take('/api/flash-plan');
      assert.equal(payload.loader_source,scenario === 'image' ? 'image' : 'builtin');
      assert.equal(payload.target_storage,undefined);
      assert.ok(!h.requests.some(r => r.url === '/api/task-start'));
      continue;
    }
    const request = h.take('/api/task-start'), {payload} = request;
    assert.equal(payload.kind,'nor-backup');
    assert.equal(payload.inventory_only,true);
    assert.equal(payload.read_system,true);
    assert.equal(payload.target_generation,target.target_generation);
    assert.equal(payload.artifact_id,undefined);
    submit.click();
    assert.equal(h.paths.filter(url=>url==='/api/task-start').length,1);
    if (scenario === 'lost') {
      request.reject(new Error('lost response')); await drain();
      assert.ok(!h.requests.some(r => r.url === '/api/flash-plan'));
      assert.match(h.get('fl-status').textContent,/请查询原读取任务/);
      continue;
    }
    const candidate = scenario === 'uncertain' ? {...disk,capacity_verified:false} : disk;
    const inventory = k1 ? {...k1ExactList,storages:scenario === 'multiple' ? k1ExactList.storages : [candidate]}
      : {...k3Both,storages:scenario === 'multiple' ? [candidate,{...disk,id:'nvme:1'}] : [k3UFS,candidate]};
    const receipt = {id:chip+'-preview', state:'completed', kind:'flash', request_id:payload.request_id,
      result:{target_generation:loader.target_generation}, flash:{operation:'storage-inventory',
        storage_inventory_only:true, write_result:'not-started', storage_inventory:inventory}};
    request.resolve({task:receipt}); await drain();
    h.take('/api/flash-events').resolve({events:[]});
    if (scenario === 'stale') {
      h.take('/api/flash-discover').resolve({targets:[{...loader,serial:'ANOTHER'}]}); await drain();
      assert.ok(!h.requests.some(r => r.url === '/api/flash-plan'));
      continue;
    }
    h.take('/api/flash-discover').resolve({targets:[loader]}); await drain();
    const caps = h.take('/api/flash-capabilities?target_id=');
    caps.resolve({...capabilities, ...loader, ...scope, loader_sources:[], artifacts:[file], storages:inventory.storages,
      storage_inventory_supported:k1 || scenario !== 'changed', k1_disk_write:k1 && scenario !== 'changed'});
    await drain();
    if (scenario !== 'single') {
      assert.ok(!h.requests.some(r => r.url === '/api/flash-plan'),scenario);
      continue;
    }
    const preview = h.take('/api/flash-plan').payload;
    assert.equal(preview.target_storage,disk.id);
    assert.equal(preview.artifact_id,file.id);
    assert.equal(preview.target_generation,loader.target_generation);
    assert.equal(preview.loader_source,undefined);
    assert.equal(preview.verify,'none');
    assert.ok(!h.requests.some(r=>r.url==='/api/task-start'));
  }
}

test('K1 disk-aware loader requires a choice from both detected disks for local and URL images', () => checkK1Disks(k1ExactList, true));

async function checkK1Disks(inventory, selectable = false) {
  const physical = inventory.inventory_scope === 'physical';
  for (const flow of ['normal', 'fast']) {
    const h = harness();
    const target = {...norTarget, serial:'SIM-K1', chip:'k1', mode:'bootrom', supported:true};
    h.api.open(target, null, false, flow);
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    const scope = {storage_inventory_scope:inventory.inventory_scope, k1_disk_write:selectable};
    h.take('/api/flash-capabilities?target_id=').resolve({...k1BootInventory, ...target, ...scope}); await drain();
    const read = h.get(flow === 'normal' ? 'fl-read-nor' : 'fl-fast-read-disks');
    assert.equal(read.hidden, false);
    assert.equal(read.disabled, false);
    assert.equal(read.textContent, physical ? '读取磁盘列表' : '读取当前系统盘分区表');
    if (flow === 'fast') {
      assert.equal(h.get('fl-fast-disk-tools').open, true);
      assert.match(h.get('fl-status').textContent, /加载临时 U-Boot/);
      assert.equal(h.get('fl-fast-start').disabled, true);
    }
    assert.equal(h.get('fl-fast-inventory-options').hidden, true);
    assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
    read.click();
    const {payload, resolve} = h.take('/api/task-start');
    assert.equal(payload.inventory_only, true);
    assert.equal(payload.read_system, true);
    assert.equal(payload.temporary_snapshot, undefined);
    assert.equal(payload.include_versions, undefined);
    assert.equal(payload.artifact_id, undefined);
    assert.equal(payload.target_generation, target.target_generation);
    assert.equal(h.get('fl-mode').value, 'full');
    const loader = {...target, mode:'loader', target_generation:'fresh-k1-loader'};
    const receipt = {id:'k1-gpt', state:'completed', kind:'flash', request_id:payload.request_id,
      result:{target_generation:loader.target_generation}, flash:{operation:'storage-inventory',
        storage_inventory_only:true, write_result:'not-started', storage_inventory:inventory}};
    resolve({task:receipt}); await drain();
    h.take('/api/flash-events').resolve({events:[]});
    h.take('/api/flash-discover').resolve({targets:[loader]}); await drain();
    if (flow === 'fast') { h.take('/api/tasks').resolve({tasks:[receipt]}); await drain(); }
    const lookup = h.take('/api/flash-capabilities?target_id=');
    assert.match(lookup.url, /target_generation=fresh-k1-loader/);
    lookup.resolve({...capabilities, ...loader, ...scope, storage_inventory_supported:true, storage_inventory_only:true,
      storage_inventory_versions_supported:false, stream_flash_supported:true, nor_workspace_supported:false, storages:inventory.storages});
    await drain();
    assert.equal(h.get('fl-storage-details').open, true);
    assert.equal(h.get('fl-system').hidden, false);
    const parts = h.get('fl-system-parts').textContent;
    if (selectable) {
      const fast = flow === 'fast';
      const box = h.get(fast ? 'fl-fast-storage' : 'fl-target-storage');
      assert.match(h.get('fl-system-origin').textContent, /核对本次写入/);
      assert.match(box.textContent, /mmc:2.*nvme:0/);
      assert.equal(box.value, '');
      if (fast) {
        assert.equal(h.get('fl-fast-manual-disks').hidden, true);
        assert.equal(h.get('fl-fast-nor-field').hidden, true);
        h.get('fl-fast-url').value = 'https://images.example.test/system.tar.gz';
        h.get('fl-fast-url').emit('input');
      } else {
        h.get('fl-artifact').value = artifact.id;
        h.get('fl-artifact').emit('change');
      }
      await drain();
      const submit = h.get(fast ? 'fl-fast-start' : 'fl-plan');
      assert.equal(submit.disabled, true);
      box.value = 'nvme:0'; box.emit('change'); await drain();
      assert.equal(submit.disabled, false);
      submit.click();
      const result = h.take(fast ? '/api/flash-stream' : '/api/flash-plan').payload;
      assert.equal(result.target_generation, loader.target_generation);
      assert.equal(fast ? result.system_storage : result.target_storage, 'nvme:0');
      continue;
    }
    if (physical) {
      assert.match(h.get('fl-system-origin').textContent, inventory.storages.length ? /仅供查看/ : /未发现可读取/);
      if (inventory.unresponsive_slots) {
        assert.match(h.get('fl-system-origin').textContent, /未响应的槽位 · mmc:2/);
        assert.doesNotMatch(parts, /mmc:2/);
      }
      if (inventory.storages.length) {
        assert.match(parts, /NVMe · nvme:0/);
        assert.match(parts, /未读取到有效的系统盘分区表/);
      }
      if (inventory.storages.length > 1) {
        assert.match(parts, /eMMC · mmc:2 · ≈/);
        assert.match(parts, /emmc-esp/);
      }
      for (const selector of ['fl-target-storage', 'fl-fast-storage'])
        assert.doesNotMatch(h.get(selector).textContent, /nvme:0|mmc:2/);
    } else {
      assert.match(h.get('fl-system-origin').textContent, /未核实物理介质和实际容量/);
      assert.match(parts, /rootfs/);
    }
    assert.doesNotMatch(h.get('fl-system-parts').textContent, /尚未读取/);
    assert.equal(h.get('fl-storage-summary').textContent, physical ? '磁盘列表与分区' : '当前系统盘分区表');
    assert.equal(h.get('fl-boot-config').hidden, true);
    if (flow === 'normal') {
      h.get('fl-artifact').value = artifact.id;
      h.get('fl-artifact').emit('change'); await drain();
      assert.equal(h.get('fl-plan').disabled, false);
      h.get('fl-plan').click();
      const preview = h.take('/api/flash-plan').payload;
      assert.equal(preview.target_generation, loader.target_generation);
      assert.ok(!preview.target_storage);
    } else {
      assert.equal(h.get('fl-fast-storage').value, 'auto');
      assert.match(h.get('fl-fast-storage').textContent, /当前系统盘（active）/);
      assert.equal(h.get('fl-fast-storage').children.find(node => node.value === 'auto').disabled, false);
      const next = {...target, target_id:'next-usb', target_generation:'k3-loader', chip:'k3', serial:'SIM-K3', mode:'loader'};
      h.api.open(next, null, false, 'fast');
      h.take('/api/tasks').resolve({tasks:[]}); await drain();
      h.take('/api/flash-capabilities?target_id=').resolve({...capabilities, ...next, stream_flash_supported:true}); await drain();
      assert.doesNotMatch(h.get('fl-fast-storage').textContent, /当前系统盘（active）/);
      assert.doesNotMatch(h.get('fl-system-parts').textContent, /rootfs|emmc-esp|nvme:0/);
    }
    assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
  }
}

test('K1 does not show a previous GPT after a failed read on the same loader', async () => {
  const target = {...norTarget, serial:'SIM-K1', chip:'k1', mode:'loader', supported:true};
  const inventory = {default_storage:'active', read_only:true, versions_supported:false, storages:[
    {id:'active', capacity_verified:false, capacity_source:'gpt-header', size:1073741824,
      partitions:[{name:'old-rootfs', offset:1048576, size:67108864}]}]};
  const live = {...capabilities, ...target, storage_inventory_supported:true, storage_inventory_only:true,
    storage_inventory_versions_supported:false, stream_flash_supported:true, nor_workspace_supported:false};
  const previous = {id:'old-k1-read', kind:'flash', state:'completed', result:{target_generation:target.target_generation},
    flash:{target_id:target.target_id, operation:'storage-inventory', storage_inventory_only:true,
      write_result:'not-started', storage_inventory:inventory}};
  const failed = {...previous, id:'bad-k1-read', state:'failed', error:'K1 active system disk has no readable GPT',
    flash:{...previous.flash, storage_inventory:undefined}};
  for (const flow of ['normal','fast']) {
    const h = harness();
    h.api.open(target, null, false, flow);
    h.take('/api/tasks').resolve({tasks:[previous]}); await drain();
    h.take('/api/flash-capabilities?target_id=').resolve({...live, storages:inventory.storages}); await drain();
    const read = h.get(flow === 'normal' ? 'fl-read-nor' : 'fl-fast-read-disks');
    assert.match(h.get(flow === 'normal' ? 'fl-live-gpt' : 'fl-system-parts').textContent, /old-rootfs/);
    read.click();
    const {payload, resolve} = h.take('/api/task-start');
    resolve({task:{...failed, request_id:payload.request_id}}); await drain();
    assert.equal(h.get('fl-live-gpt').hidden, true);
    assert.equal(h.get('fl-system').hidden, true);
    assert.doesNotMatch(h.get('fl-system-parts').textContent, /old-rootfs/);
  }
  const reopened = harness();
  reopened.api.open(target, null, false, 'fast');
  reopened.take('/api/tasks').resolve({tasks:[failed,previous]}); await drain();
  reopened.take('/api/flash-capabilities?target_id=').resolve({...live, storages:[]}); await drain();
  assert.equal(reopened.get('fl-system').hidden, true);
  assert.doesNotMatch(reopened.get('fl-system-parts').textContent, /old-rootfs/);
});

test('K1 partition mode still uses NOR only even when active GPT inspection is available', async () => {
  const h = harness();
  h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:norTarget, capabilities:k1BootInventory}); await drain();
  h.get('fl-mode').value = 'partitions';
  h.get('fl-mode').emit('change');
  assert.equal(h.get('fl-partition-read').textContent, '读取并备份 NOR');
  assert.equal(h.get('fl-partition-read').hidden, false);
  h.get('fl-partition-read').click(); await drain();
  const {payload} = h.take('/api/task-start');
  assert.equal(payload.kind, 'nor-backup');
  assert.equal(payload.inventory_only, undefined);
  assert.equal(payload.read_system, undefined);
  assert.equal(h.get('fl-verify').value, 'required');
});

test('K1 NOR reads automatically on entering partition mode and requires verification', async () => {
  const h = harness();
  h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:norTarget, capabilities:{...capabilities, chip:'k1',
    nor_workspace_supported:true, storage_inventory_supported:false, preparable:true, modes:['full','partitions']}});
  await drain();
  assert.equal(h.get('fl-mode').value, 'full');
  assert.equal(h.get('fl-read-nor').hidden, false);
  assert.equal(h.get('fl-read-nor').textContent, '读取并备份 NOR');
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'),false);
  h.get('fl-mode').value = 'partitions';
  h.get('fl-mode').emit('change');
  const request = h.take('/api/task-start');
  assert.equal(request.payload.kind, 'nor-backup');
  assert.equal('read_system' in request.payload, false);
  assert.equal(h.get('fl-mode').value, 'partitions');
  assert.equal(h.get('fl-verify').value, 'required');
});

test('choosing an individual K1 payload also starts the NOR read', async () => {
  const h = harness();
  h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:{...capabilities,
    chip:'k1',nor_workspace_supported:true,preparable:true}}); await drain();
  h.get('fl-cache').click();
  h.chooseImage({id:'opensbi',name:'opensbi.itb',size:512});
  assert.equal(h.get('fl-mode').value,'partitions');
  assert.equal(h.get('fl-artifact').value,'opensbi');
  assert.equal(h.take('/api/task-start').payload.kind,'nor-backup');
});

test('system storage metadata uses the proven default and changing views never changes write selections', async () => {
  const h=harness(),inventory={ec:{state:'ready',copy:'RW',version:'V00.24'},default_storage:'scsi:0',priority_source:'eeprom:UFS',storages:[
    {id:'nvme:0',size:64*1024**3,partitions:[{name:'rootfs',offset:1048576,size:4096,content:{version:'Debian 13',version_state:'identified'}}]},
    {id:'scsi:0',size:128*1024**3,partitions:[{name:'rootfs',offset:1048576,size:4096,content:{version:'Bianbu 2.3.5',version_state:'identified'}}]}, {id:'mmc:0',size:0}]};
  h.api.open(norTarget,{...norReady,flash:{...norReady.flash,storage_inventory:inventory}});await drain();
  assert.equal(h.get('fl-system').hidden,false);assert.match(h.get('fl-system-parts').children.find(el=>el.open).textContent,/scsi:0/);
  assert.match(h.get('fl-system-parts').textContent,/Bianbu 2.3.5/);
  assert.match(h.get('fl-system-origin').textContent,/EEPROM.*UFS/);
  assert.equal(h.get('fl-system-parts').children.length,3);
  assert.match(h.get('fl-ec-running').textContent,/V00.24.*RW/);
  h.get('fl-system-parts').children[0].open = true;
  assert.match(h.get('fl-system-parts').textContent,/Debian 13/);
  assert.ok(partitionRows(h).every(row=>!row.checkbox.checked));
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.url==='/api/flash-selection'),false);
  h.api.open(norTarget,{...norReady,flash:{...norReady.flash,storage_inventory:{...inventory,default_storage:'',priority_source:'ram-policy'}}});await drain();
  assert.ok(!h.get('fl-system-parts').children.some(el=>el.open));assert.match(h.get('fl-system-origin').textContent,/未能确认默认介质/);
});

test('old EEPROM edit records resolve UFS to the unique SCSI disk for viewing only', async () => {
  const h=harness(), inventory={default_storage:'',default_candidate:'',priority_source:'eeprom:UFS',storages:[
    {id:'scsi:0',size:128*1024**3,partitions:[{name:'rootfs',size:4096,offset:1048576,content:{version:'Debian 13'}}]}]};
  h.api.open(norTarget,{...norReady,flash:{...norReady.flash,storage_inventory:inventory}});await drain();
  assert.match(h.get('fl-system-parts').children.find(el=>el.open).textContent,/scsi:0/);
  assert.match(h.get('fl-system-origin').textContent,/EEPROM.*UFS/);
  assert.match(h.get('fl-system-parts').textContent,/Debian 13/);
  assert.ok(partitionRows(h).every(row=>!row.checkbox.checked));
  assert.equal(h.requests.some(r=>r.url==='/api/task-start'||r.url==='/api/flash-selection'),false);
  for (const [disks,message] of [
    [[...inventory.storages,{id:'scsi:1',size:128*1024**3,partitions:[]}],/多个匹配/],
    [[{id:'nvme:0',size:64*1024**3,partitions:[]}],/未发现与优先启动介质匹配/]]) {
    h.api.open(norTarget,{...norReady,flash:{...norReady.flash,storage_inventory:{...inventory,storages:disks}}});await drain();
    assert.ok(!h.get('fl-system-parts').children.some(el=>el.open));assert.match(h.get('fl-system-origin').textContent,message);
  }
});

test('EEPROM priority edit sends a separate fixed action and retains the flash selection scope', async () => {
  const h=harness(), inventory={default_storage:'',priority_source:'eeprom:UFS',boot_priority_editable:true,storages:[]};
  h.api.open(norTarget,{...norReady,flash:{...norReady.flash,resolved_serial:'BOARD-SAMPLE-01',storage_inventory:inventory}});await drain();
  assert.equal(h.get('fl-boot-priority').value,'UFS');assert.equal(h.get('fl-boot-save').disabled,true);
  assert.match(h.get('fl-eeprom-identity').textContent,/BOARD-SAMPLE-01/);
  h.get('fl-boot-priority').value='SSD';h.get('fl-boot-priority').emit('change');h.get('fl-boot-save').click();
  const save=h.take('/api/flash-selection');
  assert.equal(save.payload.action,'boot-priority');assert.equal(save.payload.value,'SSD');assert.equal(save.payload.expected,'UFS');
  assert.equal('selections' in save.payload,false);assert.equal(h.get('fl-boot-save').disabled,true);
  save.resolve({task:{...norReady,flash:{...norReady.flash,storage_inventory:{...inventory,priority_source:'eeprom:SSD'},
    boot_priority_change:{state:'completed',verify_result:'verified'}}}});await drain();
  assert.match(h.get('fl-boot-status').textContent,/已回读校验.*下次启动/);
  assert.ok(partitionRows(h).every(row=>!row.checkbox.checked));
});

test('Go EEPROM boot priority keeps the inventory generation and looks up the original save', async () => {
  const h=harness(), replacement={...norTarget,target_generation:'prepared-priority-generation'};
  const readOnly={...capabilities,supported:false,nor_workspace_supported:false,
    storage_inventory_supported:true,storage_inventory_only:true,modes:[],artifacts:[]};
  const inventory={default_storage:'scsi:0',priority_source:'eeprom:UFS',boot_priority_editable:true,read_only:true,
    storages:[{id:'scsi:0',size:200,capacity_verified:true},{id:'nvme:0',size:200,capacity_verified:true}]};
  h.api.open(norTarget);
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target:norTarget,capabilities:readOnly}); await drain();
  h.get('fl-read-nor').click();
  const parent={id:'priority-source',kind:'flash',state:'completed',result:{target_generation:replacement.target_generation},
    flash:{operation:'storage-inventory',native_prepare:'native-storage-inventory-v1',storage_inventory_only:true,
      target_id:norTarget.target_id,storage_inventory:inventory}};
  h.take('/api/task-start').resolve({task:parent}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[replacement]}); await drain();
  h.take('/api/flash-capabilities?').resolve(readOnly); await drain();
  assert.equal(h.get('fl-boot-config').hidden,false);
  assert.equal(h.get('fl-boot-priority').value,'UFS');
  h.get('fl-boot-priority').value='SSD';h.get('fl-boot-priority').emit('change');h.get('fl-boot-save').click();
  const save=h.take('/api/flash-selection');
  assert.equal(save.payload.id,parent.id); assert.equal(save.payload.target_generation,replacement.target_generation);
  assert.equal(save.payload.expected,'UFS'); assert.equal(save.payload.value,'SSD');
  save.resolve({error:'registry outcome unknown'},503); await drain();
  assert.equal(h.get('fl-boot-save').textContent,'查询原修改任务');
  h.get('fl-boot-save').click();
  const original=h.take('/api/task?request_id=');
  assert.equal(new URL(original.url,'https://decklab.example').searchParams.get('request_id'),save.payload.request_id);
  const change={state:'completed',verify_result:'verified'};
  original.resolve({task:{id:'priority-change',kind:'flash',state:'completed',result:parent.result,
    flash:{operation:'boot-priority',native_priority:'native-boot-priority-v1',source_inventory_task_id:parent.id,
      target_id:norTarget.target_id,boot_priority_change:change,
      storage_inventory:{...inventory,priority_source:'eeprom:SSD',default_storage:'nvme:0'}}}}); await drain();
  h.take('/api/flash-events').resolve({events:[]});
  h.take('/api/flash-discover').resolve({targets:[replacement]}); await drain();
  h.take('/api/flash-capabilities?').resolve(readOnly); await drain();
  assert.match(h.get('fl-boot-status').textContent,/已回读校验.*下次启动/);
  assert.equal(h.get('fl-boot-save').disabled,true);
  assert.match(h.get('fl-system-origin').textContent,/EEPROM.*SSD/);
  assert.equal(h.requests.some(request=>request.url==='/api/flash-selection'),false);
});

test('uncertain EEPROM write cannot be resubmitted as another change', async () => {
  const h=harness(),inventory={default_storage:'',priority_source:'eeprom:UFS',boot_priority_editable:true,storages:[]};
  h.api.open(norTarget,{...norReady,flash:{...norReady.flash,storage_inventory:inventory,boot_priority_change:{state:'unknown'}}});await drain();
  assert.equal(h.get('fl-boot-priority').disabled,true);assert.equal(h.get('fl-boot-save').disabled,true);
  assert.match(h.get('fl-boot-status').textContent,/未确认/);
});

test('a completed EEPROM boot change without verified readback remains locked for a fresh inventory', async () => {
  const h=harness();
  const flash={...norReady.flash,storage_inventory:{boot_priority_editable:true,priority_source:'eeprom:SSD',storages:[]},
    boot_priority_change:{state:'completed',verify_result:'unknown'}};
  h.api.open(norTarget,{...norReady,flash}); await drain();
  assert.match(h.get('fl-boot-status').textContent,/未确认/);
  assert.equal(h.get('fl-boot-priority').disabled,true);
  h.get('fl-boot-save').click(); assert.equal(h.requests.some(r=>r.url==='/api/flash-selection'),false);
});

test('flash history includes SSH restore failures for a completed flash', async () => {
  const h = harness();
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[{id:'ssh-restore',kind:'flash',state:'completed',created:1,
    flash:{ssh_key_restore:{status:'failed',channel:'uart',message:'fixture reason'}}}]});
  await drain();
  assert.match(h.get('fl-history-list').textContent, /刷机后免密登录.*恢复失败.*串口.*fixture reason/);
});

test('flash history shows a disconnected target and its recorded commands without opening the device', async () => {
  const h = harness();
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[{id:'failed-usb',kind:'flash',state:'failed',created:1,error:'loader timeout'}]});
  await drain();
  const row = h.get('fl-history-list').children[0];
  assert.match(row.textContent, /失败.*failed-usb.*loader timeout/);
  row.open = true; row.emit('toggle');
  h.take('/api/flash-events?id=failed-usb').resolve({events:[{cursor:35,event:'command',command:'continue',status:'OKAY'}],next_after:35});
  await drain();
  assert.match(row.textContent, /35 · continue · OKAY/);
  assert.equal(h.requests.some(r => /flash-capabilities|task-start|flash-plan/.test(r.url)),false);
});

test('flash history keeps the failed Fastboot step and reports no write only with consistent evidence', async () => {
  const h = harness();
  const flash = {operation:'fastboot-sequence', storage_writes:'none', write_result:'not-started',
    failure:{step:1, state:'failed', write_started:false}, cleanup_confirmed:true};
  const record = {kind:'flash-inspect', state:'failed', outcome:'not-issued', created:1,
    error:'步骤 1 getvar:serialno FAIL: Variable not implemented', flash};
  const cases = [{}, {outcome:'unknown'}, {state:'running'}, {result:{write_result:'unknown'}},
    {flash:{...flash, failure:undefined}}, {flash:{...flash, storage_writes:'possible'}},
    {flash:{...flash, failure:{...flash.failure, write_started:true}}},
    {flash:{...flash, recovery_required:true}}, {flash:{...flash, write_result:'unknown'}},
    {flash:{...flash, cleanup_confirmed:false}}];
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:cases.map((patch,i) => ({...record, id:'read-' + i, ...patch}))});
  await drain();
  const rows = h.get('fl-history-list').children;
  assert.equal(rows.length, cases.length);
  for (const [i,row] of Array.from(rows).entries()) {
    assert.match(row.textContent, /步骤 1 getvar:serialno FAIL: Variable not implemented/);
    assert.equal(row.textContent.includes('本次未写盘。'), i === 0, 'case ' + i);
  }
});

test('flash history does not infer a read-only sequence from a lost USB target or contradictory results', async () => {
  const h = harness();
  const flash = {operation:'fastboot-sequence', storage_writes:'none', write_result:'not-started',
    failure:{step:1, state:'failed', write_started:false}, cleanup_confirmed:true};
  const media_written = {system:{target:'disk', partition_table:'gpt',
    writes:[{partition:'A', extents:[{offset:0, size:1024}]}]}};
  const record = {kind:'flash-inspect', state:'failed', outcome:'not-issued', created:1,
    error:'步骤 1 getvar:serialno（诊断 abcd）: target-not-found', flash};
  const cases = [{result:{cleanup_confirmed:true}}, {result:{cleanup_confirmed:false}},
    {result:{media_written}}, {flash:{...flash, media_written}}, {result:{write_result:{}}},
    {outcome:'unknown',flash:{...flash, storage_writes:'possible', failure:{state:'failed',write_started:true}}},
    {flash:{operation:'fastboot-sequence', write_result:'not-started'}}, {kind:'flash'},
    {flash:{...flash,recovery_required:true}}, {result:{storage_writes:'possible'}}];
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:cases.map((patch,i) => ({...record, id:'lost-' + i, ...patch}))});
  await drain();
  const rows = h.get('fl-history-list').children;
  assert.equal(rows.length, cases.length);
  for (const [i,row] of Array.from(rows).entries()) {
    assert.ok(row.textContent.includes(record.error), 'original error ' + i);
    assert.equal(row.textContent.includes('本次未写盘。'), i === 0, 'case ' + i);
    if (i) {
      assert.match(row.textContent, /写入结果需要核对/);
      assert.doesNotMatch(row.textContent, /重新检测设备/);
    }
  }
  assert.match(rows[8].textContent, /恢复占用/);
});

test('flash history keeps the original sequence error after interruption and a lost USB target', async () => {
  const h = harness();
  const record = {kind:'flash-inspect', outcome:'unknown', created:1,
    error:'步骤 2 getvar:serialno（诊断 abcd）: target-not-found',
    flash:{operation:'fastboot-sequence', write_result:'not-started', storage_writes:'possible'}};
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:['interrupted','cancelled'].map(
    state => ({...record,id:'lost-' + state,state}))});
  await drain();
  const rows = h.get('fl-history-list').children;
  assert.equal(rows.length, 2);
  for (const row of rows) {
    assert.ok(row.textContent.includes(record.error));
    assert.match(row.textContent, /写入结果需要核对/);
    assert.doesNotMatch(row.textContent, /本次未写盘|重新检测设备/);
  }
});

test('flash history reads the wait-usb stage first and falls back to version_ic', async () => {
  const h = harness();
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[{id:'wait-stage',kind:'flash-inspect',state:'completed',created:1}]});
  await drain();
  const row = h.get('fl-history-list').children[0];
  row.open = true; row.emit('toggle');
  h.take('/api/flash-events?id=wait-stage').resolve({events:[
    {cursor:1,event:'sequence-step',step:1,step_kind:'wait-usb',status:'completed',
      expected:{product_id:0x1001,version_ic:'spl',seconds:20}},
    {cursor:2,event:'sequence-step',step:2,step_kind:'wait-usb',status:'completed',
      expected:{product_id:0x1001,stage:'uboot',version_ic:'spl',seconds:20}},
  ],next_after:2});
  await drain();
  assert.match(row.textContent, /0x1001 spl 20 s/);
  assert.match(row.textContent, /0x1001 uboot 20 s/);
});

test('flash history copies all evidence pages for a failed preview', async () => {
  let copied = '';
  const h = harness(null, {copyText(value) { copied = value; return true; }});
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[{id:'preview-failed',kind:'flash-preview',
    state:'failed', created:1, error:'USB timeout', board_targets:[{serial:'FIXTURE-K3'}],
    flash_targets:[{target_id:'fixture-target',generation:'fixture-generation'}]}]});
  await drain();
  const row = h.get('fl-history-list').children[0];
  row.open = true; row.emit('toggle');
  h.take('/api/flash-events?id=preview-failed&after=0').resolve({events:[{cursor:1,event:'executor-start',
    operation:'prepare',invocation:'same-invocation', received_ms:1796400000000, usb_port:'2-3.4', usb_address:9}],
    next_after:1, has_more:true});
  await drain();
  const actions = row.children.at(-1);
  actions.children.at(-1).click();
  h.take('/api/flash-events?id=preview-failed&after=1').resolve({events:[{cursor:2,event:'host-usb',
    invocation:'same-invocation',usb_port:'2-3.4',usb_address:9,status:'remove'},{cursor:3,event:'executor-error',
    invocation:'same-invocation',boundary:'waiting-for-uboot-usb',diagnostic_id:'012345abcdef'}],next_after:3});
  await drain();
  assert.match(copied,/任务 ID preview-failed\n\nFIXTURE-K3 · fixture-target · fixture-generation\n\nUSB timeout[\s\S]*executor-start · USB 2-3\.4 @9/);
  assert.match(copied,/host-usb · USB 2-3\.4 @9 · remove/);
  assert.match(copied,/executor-error · waiting-for-uboot-usb · 012345abcdef/);
});

test('flash history pagination drops late old command replies', async () => {
  const h = harness();
  const task = {kind:'flash', state:'completed', created:1};
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing&limit=11&offset=0').resolve({tasks:Array.from({length:11}, (_, index) => ({...task, id:'old-' + index}))});
  await drain();
  const oldRow = h.get('fl-history-list').children[0];
  oldRow.open = true; oldRow.emit('toggle');
  const oldEvents = h.take('/api/flash-events?id=old-0');
  h.get('fl-history-next').click();
  assert.equal(oldEvents.options.signal.aborted, true);
  h.take('/api/tasks?category=flashing&limit=11&offset=10').resolve({tasks:[{...task, id:'second-page'}]});
  await drain();
  oldEvents.resolve({error:'late old error'}, 500);
  await drain();
  assert.match(h.get('fl-history-list').textContent, /second-page/);
  assert.equal(h.get('fl-history-status').textContent, '');
  assert.equal(h.get('fl-history-prev').disabled, false);
  assert.equal(h.get('fl-history-next').disabled, true);
});

function streamHistoryRecord(id, target = scopedUSB) {
  const sha = 'a'.repeat(64);
  return {id,kind:'flash',state:'failed',created:1,
    error:'等待分区表: stream-layout-builtin-available',flash:{operation:'stream',
      source_url:'https://images.example/os.tar.gz',write_result:'not-started',media:['system','nor'],
      target_id:target.target_id,target_generation:target.target_generation,
      builtin_layout:{system_disk:'nvme:0',recommended_sha256:sha,
        choices:[{name:'Debian.tar.gz',family:'debian',archive_sha256:sha}]}}};
}

test('flash history resumes a pending built-in layout only on the same USB connection', async () => {
  const h = harness(), record = streamHistoryRecord('b'.repeat(24));
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[record]}); await drain();
  const row = h.get('fl-history-list').children[0];
  assert.match(row.children[0].textContent,/等待确认分区表/);
  const resume = row.children.find(node => node.textContent === '继续确认分区表');
  resume.click();
  h.take('/api/flash-discover').resolve({targets:[{...scopedUSB,target_generation:'changed'}]}); await drain();
  assert.match(h.get('fl-history-status').textContent,/连接已变化/);
  assert.equal(h.get('fl-history-dialog').open,true);
  resume.click();
  h.take('/api/flash-discover').resolve({targets:[scopedUSB]}); await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-history-dialog').open,false);
  assert.equal(h.get('fl-stream-use-builtin').hidden,false);
  h.get('fl-stream-use-builtin').click(); await drain();
  assert.match(h.get('fl-reenter-description').textContent,/nvme:0.*NOR/s);
  assert.equal(h.requests.some(r => r.url === '/api/flash-stream'),false);
});

test('flash history refuses an incomplete attachment or ambiguous USB discovery', async () => {
  for (const missing of [true, false]) {
    const h = harness(), target = missing ? {...scopedUSB,target_generation:undefined} : scopedUSB;
    const record = streamHistoryRecord('b'.repeat(24), target);
    h.get('fl-history').click();
    h.take('/api/tasks?category=flashing').resolve({tasks:[record]}); await drain();
    const resume = h.get('fl-history-list').children[0].children.find(node => node.textContent === '继续确认分区表');
    resume.click();
    if (h.requests.some(entry => entry.url==='/api/flash-discover'))
      h.take('/api/flash-discover').resolve({targets:missing ? [target] : [target, {...target}]});
    await drain();
    assert.match(h.get('fl-history-status').textContent,/连接已变化/);
    assert.equal(h.get('fl-history-dialog').open,true);
    assert.equal(h.get('flash-dialog').open,false);
    assert.equal(h.requests.some(entry => entry.payload),false);
  }
});

test('flash history waits for an in-flight USB probe before reopening the write confirmation', async () => {
  const h = harness(), record = streamHistoryRecord('b'.repeat(24));
  h.api.open(scopedUSB, null, false, 'fast');
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const probe = h.take('/api/flash-target');
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[record]}); await drain();
  const row = h.get('fl-history-list').children[0];
  row.children.find(node => node.textContent === '继续确认分区表').click();
  h.take('/api/flash-discover').resolve({targets:[scopedUSB]}); await drain();
  assert.equal(h.get('fl-history-dialog').open, true);
  assert.equal(h.get('fl-stream-use-builtin').hidden, true);
  assert.equal(h.requests.some(entry => entry.url === '/api/flash-stream'), false);

  probe.resolve({target:scopedUSB, capabilities:usbCapabilities}); await drain();
  h.take('/api/flash-events').resolve({events:[]}); await drain();
  assert.equal(h.get('fl-history-dialog').open, false);
  assert.equal(h.get('fl-stream-use-builtin').hidden, false);
  assert.match(h.get('fl-task-id').textContent, new RegExp(record.id));
});

test('only the latest history click may reopen a built-in flash review', async () => {
  const h = harness(), second = {...scopedUSB,target_id:'another-usb',target_generation:'another-generation'};
  const firstRecord = streamHistoryRecord('b'.repeat(24)), secondRecord = streamHistoryRecord('c'.repeat(24), second);
  h.get('fl-history').click();
  h.take('/api/tasks?category=flashing').resolve({tasks:[firstRecord, secondRecord]}); await drain();
  const resume = index => h.get('fl-history-list').children[index].children.find(node => node.textContent === '继续确认分区表');
  resume(0).click();
  const early = h.take('/api/flash-discover');
  resume(1).click();
  const latest = h.take('/api/flash-discover');
  early.resolve({targets:[scopedUSB,second]}); await drain();
  assert.equal(h.get('fl-history-dialog').open,true);
  assert.equal(h.get('flash-dialog').open,false);
  latest.resolve({targets:[scopedUSB,second]}); await drain();
  assert.equal(h.get('fl-history-dialog').open,false);
  assert.match(h.get('fl-task-id').textContent,new RegExp(secondRecord.id));
  assert.equal(h.get('fl-stream-use-builtin').hidden,false);
  assert.equal(h.requests.some(entry => entry.payload),false);
});

// Bound-board entries use the control slot inventory and USB-only task receipts.
function boundPanel(h) { return h.get('fl-bound-boards'); }
function boundRows(h) {
  const wrapper = boundPanel(h).children[0];
  const table = wrapper && wrapper.children.find(child => child.tagName === 'table');
  return table ? table.children.slice(1) : [];
}
function boundRow(h, serial) { return boundRows(h).find(row => row.dataset.serial === serial); }
function boundButton(h, serial) {
  const row = boundRow(h, serial);
  const cell = row && row.children[4];
  return cell && cell.children.find(child => child.tagName === 'button');
}
async function boundInventory(h, devices, wiring, features = {usb_only_download:true}) {
  h.take('/api/devices').resolve(devices, devices.error ? 503 : 200);
  h.take('/api/control-slots').resolve(wiring, wiring.error ? 503 : 200);
  h.take('/api/capabilities').resolve({features});
  await drain();
}
async function openBoundHome(h, devices, bindings, features) {
  h.api.open(null);
  await drain();
  await boundInventory(h, {devices}, {serial_bindings:bindings}, features);
}
const panelControls = {isOwner: () => true, clientId: 'client-1'};
const liveDevice = {key:'dev-live', serial:'SN-EXAMPLE-1', label:'Pico', by_path:'1.1',
  port_alias:'PORT_A', port_addressable:true, alive:true, present:true, connection_id:'connection-1'};
const usbDevice = {key:'dev-usb', serial:'SN-EXAMPLE-2', label:'Muse', by_path:'1.2',
  port_alias:'PORT_B', port_addressable:true, alive:false, present:true, connection_id:''};

test('the USB shortcut starts with the picker and leaves slot controls to the regular workspace', async () => {
  const h = harness(undefined, panelControls);
  h.api.open(null, null, 'usb', 'normal');
  h.take('/api/flash-discover').resolve({targets:[]});
  await drain();
  const setup = h.get('fl-setup');
  const pickerBeforeImage = () => setup.children.indexOf(h.get('fl-connect')) < setup.children.indexOf(h.get('fl-image-section'));
  assert.equal(pickerBeforeImage(), true);
  assert.equal(boundPanel(h).hidden, true);
  assert.equal(h.paths.includes('/api/control-slots'), false);
  assert.equal(h.get('fl-discover').disabled, false);
  assert.equal(h.requests.some(row => row.payload), false);
  h.get('fl-close').click();
  await openBoundHome(h, [liveDevice], [{serial:liveDevice.serial, slot:0}]);
  assert.equal(pickerBeforeImage(), false);
  assert.equal(boundPanel(h).hidden, false);
  assert.equal(boundRows(h).length, 1);
});

test('bound boards list port aliases, slots and serials in port order; a live board opens the existing flow', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [liveDevice, usbDevice],
    [{serial:'SN-EXAMPLE-2', slot:1}, {serial:'SN-EXAMPLE-1', slot:0}], {usb_only_download:true});
  assert.equal(boundPanel(h).hidden, false);
  const rows = boundRows(h);
  assert.equal(rows.length, 2);
  assert.deepEqual(rows.map(row => row.dataset.serial), ['SN-EXAMPLE-1', 'SN-EXAMPLE-2']);
  assert.match(rows[0].textContent, /PORT_A/);
  assert.match(rows[0].textContent, /槽位 0/);
  assert.match(rows[0].textContent, /串口在线/);
  assert.match(rows[1].textContent, /PORT_B/);
  assert.match(rows[1].textContent, /槽位 1/);
  assert.match(rows[1].textContent, /只有 USB/);

  // A live console keeps the existing page-board controlled download unchanged.
  boundButton(h, 'SN-EXAMPLE-1').click();
  const capabilitiesRequest = h.take('/api/flash-capabilities?key=dev-live');
  capabilitiesRequest.resolve({...capabilities, target_id:'live-usb', target_generation:'live-generation',
    board_serial:'SN-EXAMPLE-1', serial:'SN-EXAMPLE-1', present:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'], wiring:{revision:'revision-1'}}); await drain();
  assert.equal(boundPanel(h).hidden, true);
  assert.equal(h.get('flash-dialog').dataset.entry, 'device');
});

test('a non-owner never requests wiring or shows the bound-board entry', async () => {
  const h = harness(undefined, {isOwner:()=>false});
  h.api.open(null); await drain();
  h.api.refreshWiring(); await drain();
  assert.equal(boundPanel(h).hidden, true);
  assert.ok(!h.paths.includes('/api/control-slots'));
});

test('only saved slots appear, preferring serial control, with suspended and network-only offline boards blocked', async () => {
  const h = harness(undefined, panelControls);
  h.api.open(null); await drain();
  await boundInventory(h, {devices:[liveDevice, usbDevice, {...liveDevice, serial:'UNBOUND'}]}, {
    bindings:[{key:'A/2', serial:liveDevice.serial}, {key:'A/3', serial:usbDevice.serial},
      {key:'B/1', serial:'OFFLINE'}, {key:'B/2', serial:'PENDING', suspended_on:'example-port'}],
    serial_bindings:[{slot:0, serial:usbDevice.serial}],
  });
  assert.equal(boundRows(h).length, 4);
  assert.equal(boundRow(h, 'UNBOUND'), undefined);
  assert.match(boundRow(h, usbDevice.serial).textContent, /ESPHome 槽位 0/);
  assert.equal(boundButton(h, usbDevice.serial).disabled, false);
  assert.match(boundRow(h, 'PENDING').textContent, /换板待确认/);
  assert.equal(boundButton(h, 'PENDING'), undefined);
  assert.equal(boundButton(h, 'OFFLINE').disabled, true);
  assert.match(boundRow(h, 'OFFLINE').textContent, /此页面不支持仅通过网络槽位/);
  boundButton(h, 'OFFLINE').emit('click');
  assert.match(boundRow(h, liveDevice.serial).textContent, /Home Assistant 槽位 2/);
  boundButton(h, liveDevice.serial).click();
  h.take('/api/flash-capabilities?key=dev-live');
  assert.ok(!h.paths.includes('/api/usb-download-resolve'));
});

test('a residual target keeps the list, blocks its own row and allows a different live board', async () => {
  for (const alive of [true, false]) {
    const h = harness(undefined, panelControls);
    const target = {target_id:'residual', target_generation:'gen', serial:usbDevice.serial, mode:'loader'};
    h.api.discover();
    h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
    h.take('/api/tasks').resolve({tasks:[]}); await drain();
    h.take('/api/flash-target').resolve({target, capabilities}); await drain();
    await boundInventory(h, {devices:[liveDevice, {...usbDevice, alive, connection_id:alive ? 'other' : ''}]},
      {serial_bindings:[{serial:usbDevice.serial, slot:1}, {serial:liveDevice.serial, slot:2}]});
    assert.equal(boundPanel(h).hidden, false);
    const same = boundButton(h, usbDevice.serial);
    assert.equal(same.disabled, true);
    assert.match(same.textContent, /当前目标/);
    const before = h.paths.length;
    same.emit('click'); await drain();
    assert.equal(h.paths.length, before);
    if (alive) {
      h.get('fl-artifact').value=artifact.id; h.get('fl-artifact').emit('change');
      assert.equal(boundPanel(h).hidden, true);
    } else {
      boundButton(h, liveDevice.serial).click();
      h.take('/api/flash-capabilities?key=dev-live');
      assert.equal(h.get('flash-dialog').dataset.entry, 'device');
    }
    assert.ok(!h.paths.includes('/api/usb-download-resolve') && !h.paths.includes('/api/task-start'));
  }
});

test('a passive bound inventory can finish during a USB read but a wiring change invalidates it', async () => {
  for (const changed of [false, true]) {
    const h = harness(undefined, panelControls);
    const target = await selectDuplicateSerialPort(h);
    h.get('fl-identity-read').click();
    const pending = h.take('/api/flash-target');
    assert.equal(boundPanel(h).hidden, true);
    await boundInventory(h, {devices:[usbDevice]}, {serial_bindings:[{serial:usbDevice.serial, slot:1}]});
    assert.equal(boundPanel(h).hidden, true);
    if (changed) h.api.refreshWiring();
    pending.resolve({task:{id:'inspect',state:'completed',result:{operation:'eeprom-read',
      target_id:target.target_id,target_generation:target.target_generation,usb:target.usb,serial:target.serial}}});
    await drain();
    if (changed) await boundInventory(h, {devices:[]}, {serial_bindings:[]});
    assert.equal(boundPanel(h).hidden, false);
    assert.equal(Boolean(boundButton(h, usbDevice.serial)), !changed);
    assert.equal(h.paths.filter(path => path === '/api/devices').length, changed ? 2 : 1);
    assert.equal(h.requests.length, 0);
  }
});

test('device and wiring failures are distinct, and refreshed bindings replace the previous list', async () => {
  const h = harness(undefined, panelControls);
  const wiring = {serial_bindings:[{serial:liveDevice.serial, slot:0}]};
  h.api.open(null); await drain();
  await boundInventory(h, {error:'device failure'}, wiring);
  assert.match(boundPanel(h).textContent, /读取设备列表失败：device failure/);
  assert.doesNotMatch(boundPanel(h).textContent, /槽位绑定失败|还没有已绑定/);
  h.api.refreshWiring();
  await boundInventory(h, {devices:[liveDevice]}, {error:'wiring failure'});
  assert.match(boundPanel(h).textContent, /读取槽位绑定失败：wiring failure/);
  assert.equal(boundRows(h).length, 0);
  h.api.refreshWiring();
  await boundInventory(h, {devices:[liveDevice]}, {});
  assert.match(boundPanel(h).textContent, /还没有已绑定/);
  h.api.refreshWiring();
  await boundInventory(h, {devices:[liveDevice]}, wiring);
  assert.equal(boundRows(h).length, 1);
});

test('late list replies cannot replace a newer refresh or repaint a closed workspace', async () => {
  const h = harness(undefined, panelControls);
  h.api.open(null); await drain();
  const old = h.take('/api/control-slots');
  h.take('/api/devices').resolve({devices:[liveDevice]});
  h.take('/api/capabilities').resolve({});
  h.api.refreshWiring();
  await boundInventory(h, {devices:[]}, {bindings:[{key:'A/1', serial:'NEW'}]});
  old.resolve({bindings:[{key:'B/2', serial:'OLD'}]}); await drain();
  assert.deepEqual(boundRows(h).map(row => row.dataset.serial), ['NEW']);
  h.api.refreshWiring();
  h.get('fl-close').click(); h.get('flash-dialog').emit('close');
  await boundInventory(h, {devices:[]}, {bindings:[{key:'B/2', serial:'LATE'}]});
  assert.equal(boundPanel(h).hidden, true);
  assert.equal(boundRow(h, 'LATE'), undefined);
});

test('degraded device replies and directory invalidation block stale board actions through recovery', async () => {
  let degraded = false;
  const h = harness(undefined, {...panelControls, degraded:()=>degraded});
  const wiring = {serial_bindings:[{slot:0, serial:usbDevice.serial}, {slot:1, serial:liveDevice.serial}]};
  h.api.open(null); await drain();
  for (const reply of [{registry_degraded:true, devices:[]}, {devices:[{...liveDevice, registry_degraded:true}]}]) {
    await boundInventory(h, reply, wiring);
    for (const device of [usbDevice, liveDevice]) {
      const button = boundButton(h, device.serial);
      assert.equal(button.disabled, true);
      button.emit('click');
    }
    h.api.refreshWiring();
  }
  await boundInventory(h, {devices:[liveDevice]}, wiring);
  const stale = boundButton(h, usbDevice.serial);
  stale.click();
  const resolve = h.take('/api/usb-download-resolve');
  degraded = true; h.api.invalidateUSB();
  stale.emit('click');
  degraded = false; h.api.refreshUSB(); await drain();
  resolve.resolve({mode:'console', serial:usbDevice.serial}); await drain();
  await boundInventory(h, {devices:[liveDevice]}, wiring);
  assert.equal(h.paths.filter(p => p === '/api/usb-download-resolve').length, 1);
  assert.ok(!h.paths.includes('/api/flash-capabilities'));
  assert.equal(h.requests.some(r=>r.url === '/api/devices'), false);
  assert.equal(boundButton(h, liveDevice.serial).disabled, false);
});

test('console recovery uses the fresh live device even if the wiring request failed', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:usbDevice.serial, slot:1}], {usb_only_download:true});
  boundButton(h, usbDevice.serial).click();
  h.take('/api/usb-download-resolve').resolve({mode:'console', serial:usbDevice.serial}); await drain();
  await boundInventory(h, {devices:[{...usbDevice, alive:true, connection_id:'fresh'}]}, {error:'unavailable'});
  h.take('/api/flash-capabilities?key=dev-usb');
});

const savedUSB = {slot:0, serial:usbDevice.serial, controller_key:'ctrl-example'};
const missingUSB = {ok:false, mode:'unavailable', error:'请先接上日志串口。请在“USB 串口接线”中核对。',
  code:'usb-download-no-known-port'};

test('only the missing-port resolve code offers the pending UART list and never retries or chooses a port', async () => {
  for (const code of [undefined, 'usb-download-multiple-ports', 'usb-download-no-known-port']) {
    const visits = [];
    const h = harness(undefined, {...panelControls, openPendingPorts:hint=>visits.push(hint), openWiring:()=>assert.fail()});
    await openBoundHome(h, [usbDevice], [savedUSB]);
    boundButton(h, usbDevice.serial).click();
    h.take('/api/usb-download-resolve').resolve({...missingUSB, code}, 409); await drain();
    if (code === missingUSB.code) {
      h.take('/api/control-slots').resolve({serial_bindings:[savedUSB]}); await drain();
    }
    const notice = boundPanel(h).children[0].children.at(-1);
    assert.match(notice.textContent, /接上日志串口.*USB 串口接线/);
    assert.doesNotMatch(notice.textContent, /批量识别/);
    const action = notice.children.find(node=>node.tagName === 'button');
    assert.equal(visits.length, 0);
    if (code === missingUSB.code) {
      assert.equal(action.textContent, '查看待识别串口');
      action.click(); action.emit('click');
      h.take('/api/control-slots').resolve({serial_bindings:[savedUSB]}); await drain();
      assert.equal(visits.length, 1);
      assert.match(visits[0], /SN-EXAMPLE-2.*ctrl-example.*槽位 0.*请选择/);
      assert.equal(h.get('flash-dialog').open, false);
    } else assert.equal(action, undefined);
    assert.deepEqual(h.paths.filter(p=>p === '/api/usb-download-resolve'
      || p === '/api/identify-batch' || p === '/api/task-start'), ['/api/usb-download-resolve']);
    assert.ok(!h.requests.some(r=>r.url === '/api/control-slots'));
  }
});

test('a missing-port reply cannot offer obsolete serial wiring after a type, controller or slot change', async () => {
  for (const changed of [{bindings:[{serial:usbDevice.serial, key:'A/2', origin:'https://a.example.test'}]},
    {}, {serial_bindings:[{...savedUSB, controller_key:'other'}]}, {serial_bindings:[{...savedUSB, slot:2}]},
    {serial_bindings:[{...savedUSB, suspended_on:'example'}]}, {error:'unavailable'}]) {
    const h = harness(undefined, {...panelControls, openPendingPorts:()=>assert.fail()});
    await openBoundHome(h, [usbDevice], [savedUSB]);
    boundButton(h, usbDevice.serial).click();
    h.take('/api/usb-download-resolve').resolve(missingUSB, 409); await drain();
    h.take('/api/control-slots').resolve(changed, changed.error ? 503 : 200); await drain();
    assert.match(boundPanel(h).textContent, /无法确认原接线.*刷新列表/);
    assert.doesNotMatch(boundPanel(h).textContent, /查看待识别串口|USB 串口接线/);
    assert.equal(boundRows(h).length, 0);
  }
});

test('a pending-port click rechecks the original slot before leaving the workspace', async () => {
  const h = harness(undefined, {...panelControls, openPendingPorts:()=>assert.fail()});
  await openBoundHome(h, [usbDevice], [savedUSB]);
  boundButton(h, usbDevice.serial).click();
  h.take('/api/usb-download-resolve').resolve(missingUSB, 409); await drain();
  h.take('/api/control-slots').resolve({serial_bindings:[savedUSB]}); await drain();
  boundPanel(h).children[0].children.at(-1).children.find(node=>node.tagName === 'button').click();
  h.take('/api/control-slots').resolve({serial_bindings:[]}); await drain();
  assert.equal(h.get('flash-dialog').open, true);
  assert.match(boundPanel(h).textContent, /无法确认原接线/);
});

test('flash home opens physical slot controls without switching a board or starting a download', async () => {
  for (const capability of [true, undefined, false]) {
    const visits = [];
    const h = harness(undefined, {...panelControls, openWiring:value=>visits.push(value)});
    h.api.open(null);
    await drain();
    await boundInventory(h, {devices:[]}, {serial_slot_control:capability, serial_bindings:[]});
    const button = boundPanel(h).children[0].children[0].children.find(node=>node.textContent.includes('按槽位复位'));
    assert.equal(!!button, capability === true);
    if (button) {
      button.click();
      assert.equal(visits.length, 1);
      assert.deepEqual({...visits[0]}, {controlOnly:true});
      assert.equal(h.get('flash-dialog').open, true);
      assert.ok(!h.paths.includes('/api/usb-download-resolve') && !h.paths.includes('/api/task-start'));
      assert.equal(h.requests.filter(entry => entry.payload && entry.payload.action !== 'list').length, 0);
    }
  }
});

test('network wiring carries the complete saved source and distinguishes reused slot numbers', async () => {
  const visits = [];
  const h = harness(undefined, {...panelControls, openPendingPorts:()=>assert.fail(), openWiring:b=>visits.push(b)});
  h.api.open(null); await drain();
  const bindings = [{serial:'ONE', key:'A/2', origin:'https://a.example.test'},
    {serial:'TWO', key:'B/2', origin:'https://b.example.test'}];
  await boundInventory(h, {devices:[]}, {bindings:[...bindings,
    {serial:'BAD', key:'C/2', origin:'https://example.test/?private=omit-me'}],
    serial_bindings:[savedUSB, {...savedUSB, serial:'OTHER', controller_key:'other-controller'}]});
  assert.doesNotMatch(boundPanel(h).textContent, /omit-me/);
  assert.match(boundRow(h, savedUSB.serial).textContent, /ctrl-example/);
  assert.match(boundRow(h, 'OTHER').textContent, /other-controller/);
  assert.equal(visits.length, 0);
  for (const binding of bindings) {
    const row = boundRow(h, binding.serial);
    assert.ok(row.children[1].textContent.includes(binding.origin + ' · ' + binding.key));
    assert.match(row.textContent, /请接上日志串口/);
    row.children[4].children.find(node=>node.tagName === 'button' && node.textContent.includes('批量识别')).click();
    assert.deepEqual({...visits.at(-1)}, binding);
  }
  assert.equal(visits.length, 2);
  assert.equal(h.get('flash-dialog').open, true);
  assert.ok(!h.paths.includes('/api/usb-download-resolve') && !h.paths.includes('/api/identify-batch'));
});

test('a stale missing-port failure cannot add a pending UART action after reopening', async () => {
  const h = harness(undefined, {...panelControls, openPendingPorts:()=>assert.fail()});
  await openBoundHome(h, [usbDevice], [{slot:0, serial:usbDevice.serial}]);
  boundButton(h, usbDevice.serial).click();
  const late = h.take('/api/usb-download-resolve');
  // A new session can start before the browser delivers the previous close event.
  h.get('fl-close').click();
  await openBoundHome(h, [liveDevice], [{slot:1, serial:liveDevice.serial}]);
  h.get('flash-dialog').emit('close');
  late.resolve({error:'late failure', code:'usb-download-no-known-port'}, 409); await drain();
  assert.doesNotMatch(boundPanel(h).textContent, /late failure|待识别串口/);
  assert.equal(boundButton(h, liveDevice.serial).disabled, false);
});

function usbRun(request) {
  return {id:'example-run', kind:'hardware-enter-download', actor:'web', state:'running',
    request_id:request.payload.request_id, board_targets:[usbDevice.serial]};
}

test('a wiring change during USB download rechecks bindings before any old row can be reused', async () => {
  for (const accepted of [false, true]) {
    const h = harness(undefined, panelControls);
    await openBoundHome(h, [usbDevice], [savedUSB]);
    const old = boundButton(h, usbDevice.serial);
    old.click();
    const pending = h.take('/api/usb-download-resolve'), task = usbRun(pending);
    h.api.refreshWiring();
    h.api.refreshWiring();
    old.emit('click');
    assert.equal(h.requests.length, 0);
    if (accepted) {
      pending.resolve({mode:'usb-only', task}); await drain();
      const poll = h.take('/api/task?id=example-run');
      poll.resolve({task:{...task,state:'completed',result:{flash_target:{
        serial:usbDevice.serial, target_id:'fresh', target_generation:'next'}}}});
    } else {
      pending.resolve({error:'reservation still active'}, 423);
    }
    await drain();
    assert.ok(h.get('fl-bound-run').textContent.includes(pending.payload.request_id));
    assert.match(h.get('fl-bound-run').textContent, accepted ? /example-run/ : /reservation still active/);
    old.emit('click');
    await boundInventory(h, {devices:[liveDevice]}, {serial_bindings:[{slot:2, serial:liveDevice.serial}]});
    old.emit('click');
    assert.equal(boundButton(h, usbDevice.serial), undefined);
    assert.equal(boundButton(h, liveDevice.serial).disabled, false);
    assert.equal(h.paths.filter(path => path === '/api/usb-download-resolve').length, 1);
    assert.equal(h.paths.includes('/api/flash-capabilities'), false);
    assert.equal(h.requests.length, 0);
  }
});

test('choosing and clearing an image preserves the original USB task without adopting it over another selection', async () => {
  const h = harness(undefined, panelControls);
  const target = {target_id:'residual', target_generation:'gen', serial:liveDevice.serial, mode:'loader'};
  h.api.discover();
  h.take('/api/flash-discover').resolve({targets:[target]}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/flash-target').resolve({target, capabilities}); await drain();
  const inventory = () => boundInventory(h, {devices:[liveDevice,usbDevice]}, {serial_bindings:[savedUSB]});
  await inventory();
  const oldButton = boundButton(h, usbDevice.serial);
  oldButton.click();
  const pending = h.take('/api/usb-download-resolve'), task = usbRun(pending);
  h.get('fl-cache').click(); h.chooseImage(artifact); await drain();
  assert.equal(boundPanel(h).hidden, true);
  pending.resolve({mode:'usb-only', task}); await drain();
  const poll = h.take('/api/task?id=example-run');
  assert.ok(h.get('fl-bound-run').textContent.includes(task.request_id));
  assert.match(h.get('fl-bound-run').textContent, /example-run/);
  h.get('fl-source-clear').click(); await drain();
  await inventory();
  oldButton.emit('click');
  assert.equal(boundButton(h, usbDevice.serial), undefined);
  assert.match(boundPanel(h).textContent, /example-run/);
  const before = h.get('fl-status').textContent;
  poll.resolve({task:{...task,state:'completed',result:{flash_target:{
    serial:usbDevice.serial, target_id:'new-target', target_generation:'new-generation'}}}}); await drain();
  assert.equal(h.get('fl-status').textContent, before);
  assert.match(h.get('fl-bound-run').textContent, /example-run.*下载任务已结束/);
  assert.equal(h.paths.filter(p=>p === '/api/usb-download-resolve').length, 1);
  assert.ok(!h.paths.includes('/api/flash-capabilities'));
});

test('lost USB submissions query the original request only and report an unconfirmed result', async () => {
  for (const found of [false, true]) {
    const h = harness(undefined, panelControls);
    await openBoundHome(h, [usbDevice], [savedUSB]);
    boundButton(h, usbDevice.serial).click();
    const request = h.take('/api/usb-download-resolve');
    request.reject(new Error('lost')); await drain();
    const query = h.take('/api/task?request_id=' + request.payload.request_id);
    assert.ok(query.url.endsWith('serial=' + usbDevice.serial));
    if (found) {
      const task = usbRun(request);
      query.resolve({task}); await drain();
      h.take('/api/task?id=example-run').resolve({task:{...task,state:'failed',outcome:'unknown'}});
    } else query.resolve({error:'no record'}, 404);
    await drain();
    assert.equal(h.paths.filter(p=>p === '/api/usb-download-resolve').length, 1);
    assert.match(h.get('fl-bound-run').textContent, /未确认/);
    assert.ok(h.get('fl-bound-run').textContent.includes(request.payload.request_id));
  }
});

test('resolve and polling receipts must match the original request, actor, operation and board', async () => {
  for (const change of [{request_id:'other'}, {actor:'other'}, {kind:'identify'}, {board_targets:['other']}]) {
    for (const atStart of [true, false]) {
      const h = harness(undefined, panelControls);
      await openBoundHome(h, [usbDevice], [savedUSB]);
      boundButton(h, usbDevice.serial).click();
      const pending = h.take('/api/usb-download-resolve'), task = usbRun(pending);
      if (!atStart) { pending.resolve({mode:'usb-only', task}); await drain(); }
      const reply = atStart ? pending : h.take('/api/task?id=example-run');
      reply.resolve({mode:'usb-only', task:{...task, ...change, state:'completed', result:{flash_target:{
        serial:usbDevice.serial, target_id:'wrong-target', target_generation:'generation'}}}}); await drain();
      assert.match(boundPanel(h).textContent, /不匹配.*未确认/);
      assert.ok(!h.paths.includes('/api/flash-capabilities'));
      assert.equal(h.paths.filter(p=>p === '/api/usb-download-resolve').length, 1);
    }
  }
});

test('a USB-only board submits the resolve route and adopts the published flashing target', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  const request = boundButton(h, 'SN-EXAMPLE-2');
  assert.ok(request && !request.disabled);
  request.click();
  const resolve = h.take('/api/usb-download-resolve');
  assert.deepEqual(Object.keys(resolve.payload).sort(), ['actor', 'client_id', 'request_id', 'serial']);
  assert.equal(resolve.payload.serial, 'SN-EXAMPLE-2');
  assert.equal(resolve.payload.client_id, 'client-1');
  assert.equal(resolve.payload.actor, 'web');
  assert.match(resolve.payload.request_id, /^[0-9a-f]{32}$/);
  const running = {id:'usb-task-1', kind:'hardware-enter-download', state:'running', actor:'web',
    request_id:resolve.payload.request_id, progress:{phase:'preparing-board-controller'}};
  resolve.resolve({ok:true, available:true, mode:'usb-only', task:running}); await drain();
  assert.match(boundPanel(h).textContent, /准备控制器/);

  const poll = h.take('/api/task?id=usb-task-1');
  assert.equal(new URL(poll.url, 'http://test').searchParams.get('serial'), 'SN-EXAMPLE-2');
  poll.resolve({task:{...running, progress:{phase:'checking-usb-identity'}}}); await drain();
  assert.match(boundPanel(h).textContent, /等待新 USB 连接并核对串口关联/);

  const nextPoll = [...h.timers.values()][0]; h.timers.clear(); nextPoll(); await drain();
  h.take('/api/task?id=usb-task-1').resolve({task:{...running, state:'completed',
    result:{usb_only:true, known_port:'1.2', flash_target:{serial:'SN-EXAMPLE-2',
      target_id:'usb-target-1', target_generation:'usb-generation-1'}}}}); await drain();
  const probe = h.take('/api/flash-capabilities?target_id=usb-target-1');
  assert.equal(new URL(probe.url, 'http://test').searchParams.get('serial'), 'SN-EXAMPLE-2');
  // /api/flash-capabilities returns the capabilities object at the top level.
  probe.resolve({...capabilities, target_id:'usb-target-1', target_generation:'usb-generation-1',
    board_serial:'SN-EXAMPLE-2', serial:'SN-EXAMPLE-2', present:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  assert.equal(boundPanel(h).hidden, false);
  assert.equal(boundButton(h, usbDevice.serial).disabled, true);
  assert.match(h.get('fl-status').textContent, /已进入下载模式，已核对板卡序列号/);
  assert.equal(h.requests.some(entry => entry.url === '/api/task-start'), false);
});

test('USB adoption discards the provisional target when wiring changes during history lookup', async () => {
  for (const change of ['moved','unbound','degraded','history-failed']) {
    let degraded = false;
    const h = harness(undefined, {...panelControls, degraded:()=>degraded});
    await openBoundHome(h, [usbDevice], [savedUSB]);
    boundButton(h, usbDevice.serial).click();
    const request = h.take('/api/usb-download-resolve'), task = usbRun(request);
    request.resolve({mode:'usb-only',task}); await drain();
    const published = {target_id:'before-change',target_generation:'old-usb',serial:usbDevice.serial};
    h.take('/api/task?id=example-run').resolve({task:{...task,state:'completed',
      result:{flash_target:published}}}); await drain();
    h.take('/api/flash-capabilities').resolve({...capabilities, ...published, present:true,
      board_serial:usbDevice.serial, usb:{port_path:[1,2]}, eeprom_identity_supported:true}); await drain();
    const history = h.take('/api/tasks');
    if (change === 'degraded') { degraded = true; h.api.invalidateUSB(); }
    else h.api.refreshWiring();
    if (change === 'history-failed') history.resolve({error:'unreachable'}, 503);
    else history.resolve({tasks:[]});
    await drain();
    if (degraded) { degraded = false; h.api.refreshUSB(); await drain(); }
    const moved = change === 'moved';
    await boundInventory(h, {devices:[usbDevice]}, {serial_bindings:moved ? [
      {...savedUSB, slot:3, controller_key:'other-controller'}] : []});
    if (moved) assert.equal(boundButton(h, usbDevice.serial).disabled, false);
    else assert.equal(boundButton(h, usbDevice.serial), undefined);
    assert.match(h.get('fl-bound-run').textContent, /example-run/);
    assert.doesNotMatch(h.get('fl-status').textContent, /已进入下载模式/);
    h.get('fl-identity-read').emit('click'); await drain();
    assert.equal(h.paths.includes('/api/flash-target'), false, change);
    assert.equal(h.paths.filter(p=>p === '/api/devices').length, 2, change);
    assert.equal(h.paths.filter(p=>p === '/api/usb-download-resolve').length, 1);
  }
});

test('a console reply for a row read as USB-only reloads the list and opens the board', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  h.take('/api/usb-download-resolve').resolve({ok:true, available:true, mode:'console', serial:'SN-EXAMPLE-2'});
  await drain();
  const liveNow = {...usbDevice, key:'dev-usb-live', alive:true, connection_id:'connection-2'};
  h.take('/api/devices').resolve({devices:[liveNow]});
  h.take('/api/control-slots').resolve({serial_bindings:[{serial:'SN-EXAMPLE-2', slot:1}]});
  h.take('/api/capabilities').resolve({features:{usb_only_download:true}});
  await drain();
  const probe = h.take('/api/flash-capabilities?key=dev-usb-live');
  probe.resolve({...capabilities, target_id:'usb-live-target', target_generation:'usb-live-generation',
    board_serial:'SN-EXAMPLE-2', serial:'SN-EXAMPLE-2', present:true});
  await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  h.take('/api/hardware').resolve({actions:['enter-download'], wiring:{revision:'revision-1'}}); await drain();
  assert.equal(boundPanel(h).hidden, true);
  assert.equal(h.get('flash-dialog').dataset.entry, 'device');
});

test('a console reply with no opened serial after the reload names the next step', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  h.take('/api/usb-download-resolve').resolve({ok:true, available:true, mode:'console', serial:'SN-EXAMPLE-2'});
  await drain();
  h.take('/api/devices').resolve({devices:[usbDevice]});
  h.take('/api/control-slots').resolve({serial_bindings:[{serial:'SN-EXAMPLE-2', slot:1}]});
  h.take('/api/capabilities').resolve({features:{usb_only_download:true}});
  await drain();
  assert.match(boundPanel(h).textContent, /请刷新列表/);
  assert.doesNotMatch(boundPanel(h).textContent, /正在读取已绑定的板卡/);
});

test('a USB-only target the page did not adopt is reported as a failure', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  const resolve = h.take('/api/usb-download-resolve');
  const task = {id:'usb-task-5', kind:'hardware-enter-download', state:'running', actor:'web',
    request_id:resolve.payload.request_id, progress:{phase:'preparing-board-controller'}};
  resolve.resolve({ok:true, available:true, mode:'usb-only', task}); await drain();
  h.take('/api/task?id=usb-task-5').resolve({task:{...task, state:'completed',
    result:{flash_target:{serial:'SN-EXAMPLE-2', target_id:'usb-target-5', target_generation:'usb-generation-5'}}}});
  await drain();
  h.take('/api/flash-capabilities?target_id=usb-target-5').resolve({...capabilities,
    target_id:'usb-target-5', target_generation:'usb-generation-5', board_serial:'SN-EXAMPLE-2',
    serial:'SN-EXAMPLE-2', present:true}); await drain();
  // A running flash task takes over the workspace; targetEntry.select returns
  // without adopting the published target and without rethrowing.
  h.take('/api/tasks').resolve({tasks:[{id:'owned-task', kind:'flash', state:'running'}]}); await drain();
  assert.match(h.get('fl-status').textContent, /没有被网页采用/);
  assert.doesNotMatch(h.get('fl-status').textContent, /已进入下载模式/);
});

test('a published USB target whose board serial differs is refused', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  const resolve = h.take('/api/usb-download-resolve');
  const task = {id:'usb-task-2', kind:'hardware-enter-download', state:'running', actor:'web',
    request_id:resolve.payload.request_id, progress:{phase:'checking-usb-identity'}};
  resolve.resolve({ok:true, available:true, mode:'usb-only', task}); await drain();
  h.take('/api/task?id=usb-task-2').resolve({task:{...task, state:'completed',
    result:{flash_target:{serial:'SN-EXAMPLE-2', target_id:'usb-target-2', target_generation:'usb-generation-2'}}}});
  await drain();
  h.take('/api/flash-capabilities?target_id=usb-target-2').resolve({...capabilities,
    target_id:'usb-target-2', target_generation:'usb-generation-2', board_serial:'SN-OTHER',
    serial:'SN-EXAMPLE-2', present:true}); await drain();
  assert.equal(boundPanel(h).hidden, false);
  assert.match(boundPanel(h).textContent, /USB 刷机连接与目标板卡不一致/);
  assert.equal(h.requests.some(entry => entry.url.startsWith('/api/tasks')), false);
});

test('an unknown controller outcome asks for a wiring check and is never retried automatically', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  const resolve = h.take('/api/usb-download-resolve');
  const task = {id:'usb-task-3', kind:'hardware-enter-download', state:'running', actor:'web',
    request_id:resolve.payload.request_id, progress:{phase:'sending-board-control'}};
  resolve.resolve({ok:true, available:true, mode:'usb-only', task}); await drain();
  h.take('/api/task?id=usb-task-3').resolve({task:{...task, state:'failed', outcome:'unknown',
    error:'board control outcome unknown; inspect the original task and board before another action',
    result:{control_result:'unknown'}}}); await drain();
  assert.match(boundPanel(h).textContent, /控制器结果未确认/);
  assert.match(boundPanel(h).textContent, /不会自动重试/);
  assert.match(boundPanel(h).textContent, /usb-task-3/, 'the failed task stays visible for the record');
  assert.equal(h.requests.some(entry => entry.url === '/api/usb-download-resolve'), false, 'no automatic retry');
  assert.equal(h.timers.size, 0, 'a failed outcome is not polled again');
});

test('an older backend without the USB-only capability hides that entry and keeps the reason', async () => {
  const h = harness(undefined, panelControls);
  await openBoundHome(h, [liveDevice, usbDevice], [{serial:liveDevice.serial, slot:0}, {serial:usbDevice.serial, slot:1}], {});
  assert.equal(boundButton(h, 'SN-EXAMPLE-1') !== undefined, true, 'live boards still use the existing flow');
  assert.equal(boundButton(h, 'SN-EXAMPLE-2'), undefined);
  assert.match(boundRow(h, 'SN-EXAMPLE-2').textContent, /当前工位后端不支持只有 USB 的下载/);
});

test('every route the bound-board panel calls exists in the contract snapshot', async () => {
  const contract = JSON.parse(fs.readFileSync(path.join(__dirname, 'contracts/station-contract.json'), 'utf8'));
  const known = new Set(contract.api_routes);
  const h = harness(undefined, panelControls);
  const first = h.paths.length;
  await openBoundHome(h, [usbDevice], [{serial:'SN-EXAMPLE-2', slot:1}], {usb_only_download:true});
  boundButton(h, 'SN-EXAMPLE-2').click();
  const resolve = h.take('/api/usb-download-resolve');
  const task = {id:'usb-task-4', kind:'hardware-enter-download', state:'running', actor:'web',
    request_id:resolve.payload.request_id, progress:{phase:'preparing-board-controller'}};
  resolve.resolve({ok:true, available:true, mode:'usb-only', task}); await drain();
  h.take('/api/task?id=usb-task-4').resolve({task:{...task, state:'completed',
    result:{flash_target:{serial:'SN-EXAMPLE-2', target_id:'usb-target-4', target_generation:'usb-generation-4'}}}});
  await drain();
  h.take('/api/flash-capabilities?target_id=usb-target-4').resolve({...capabilities,
    target_id:'usb-target-4', target_generation:'usb-generation-4', board_serial:'SN-EXAMPLE-2',
    serial:'SN-EXAMPLE-2', present:true}); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  const called = h.paths.slice(first);
  assert.deepEqual(called.filter(route => route.startsWith('/api/')).filter(route => !known.has(route)), []);
  for (const route of ['/api/usb-download-resolve', '/api/devices', '/api/control-slots', '/api/capabilities'])
    assert.ok(known.has(route), 'contract snapshot lists ' + route);
});

(async () => {
  for (const [name, fn] of tests) { await fn(); console.log('ok - ' + name); }
  console.log(tests.length + ' flash frontend isolation tests passed');
})().catch(error => { console.error(error); process.exitCode = 1; });
