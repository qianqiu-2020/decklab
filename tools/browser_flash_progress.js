'use strict';

// Retained read-only task snapshots feed the real flash dialog and its normal polling path.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const MiB = 1024 * 1024;
const serial = 'DEMO-002';
const os = {component:'OS', storage:'active'};
const nor = {component:'Firmware', storage:'NOR'};
const plan = {ec:{state:'selected'}, writes:[
  {...nor, partition:'bootinfo', size:512}, {...nor, partition:'uboot', size:3 * MiB},
  {...os, partition:'ESP', size:8 * MiB}, {...os, partition:'rootfs', size:64 * MiB},
]};
const total = 512 + (3 + 8 + 64) * MiB;

function installFixture(serial) {
  const original = window.fetch;
  const fixture = window.flashProgressFixture = {current:null, writes:[], inventories:0, polls:{}, eventReads:0};
  window.fetch = (input, options) => {
    const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
    const method = options?.method || input?.method || 'GET';
    const reply = data => Promise.resolve(Response.json(data));
    if (url.pathname === '/api/access' && method === 'GET') {
      return original.call(window, input, options).then(async response =>
        reply({...await response.json(), board_recovery_authorized:true}));
    }
    if (fixture.target && url.pathname === '/api/flash-discover' && method === 'GET') {
      return reply({available:true, targets:[fixture.target]});
    }
    if (fixture.target && url.pathname === '/api/flash-target' && method === 'POST') {
      const {action} = JSON.parse(options.body || '{}');
      if (!action) return reply({target:fixture.target, capabilities:{...fixture.target,
        ...(fixture.sequence ? {supported:true, modes:['full','partitions'], custom_fastboot_sequence:true}
          : {supported:false, reason:'board-identity-read-required'})}});
      if (action === 'sequence-list' && fixture.sequence) return reply({presets:[fixture.sequence]});
    }
    if (fixture.sequence && url.pathname === '/api/image-library' && url.searchParams.get('group') === 'fastboot-sequences') {
      const {id, name, revision, script, files} = fixture.sequence;
      return reply({artifacts:[], tasks:[], sequences:[{id, name, revision, script, files:Object.keys(files), legacy_files:0}]});
    }
    if (method !== 'GET' && /^\/api\/(flash|task|image-prepare|nor|ram-boot)/.test(url.pathname)) {
      fixture.writes.push(method + ' ' + url.pathname);
      return Promise.resolve(Response.json({error:'simulated read-only progress test'}, {status:403}));
    }
    if (url.pathname === '/api/flash-capabilities' && url.searchParams.get('key') === 'demo-k3')
      return reply({supported:true, chip:'k3', binding_revision:4, modes:['full','partitions'], artifacts:[], storages:[]});
    if (url.pathname === '/api/tasks' && url.searchParams.get('target_serial') === serial) {
      fixture.inventories++;
      return reply({tasks:fixture.current ? [fixture.current] : []});
    }
    if (url.pathname === '/api/task' && url.searchParams.get('id') === fixture.current?.id) {
      const id = fixture.current.id;
      fixture.polls[id] = (fixture.polls[id] || 0) + 1;
      return reply({task:fixture.current});
    }
    if (url.pathname === '/api/flash-events') {
      fixture.eventReads++;
      return reply({events:[], next_after:0});
    }
    return original.call(window, input, options);
  };
  fixture.restore = () => {window.fetch = original; delete window.flashProgressFixture;};
}

function view() {
  const el = id => document.getElementById(id);
  const text = id => el(id)?.textContent || '';
  const meter = id => {
    const node = el(id);
    if (!node) return null;
    return {value:node.value, max:node.max, determinate:node.hasAttribute('value'),
      accessible:node.getAttribute('aria-valuetext') || ''};
  };
  return {title:text('fl-execution-title'), overall:text('fl-progress-text'), target:text('fl-write-target'),
    count:text('fl-write-count'), partition:meter('fl-partition-progress'), main:meter('fl-progress'),
    executionVisible:!el('fl-execution').hidden, overallVisible:!el('fl-progress').hidden,
    readStatus:text('fl-read-status'), readStatusVisible:!el('fl-read-status').hidden, detailsOpen:el('fl-storage-details').open,
    firmware:[...el('fl-firmware-steps').children].map(node => ({name:node.textContent, state:node.dataset.state})),
    stream:!el('fl-stream-progress').hidden, read:meter('fl-stream-read-bar'), write:meter('fl-stream-write-bar'),
    readCount:text('fl-stream-read-count'), writeCount:text('fl-stream-write-count'), rate:text('fl-stream-write-rate'),
    writeTitle:text('fl-stream-write-title'), phase:text('fl-preview-phase'), estimate:text('fl-overall-text'),
    stages:[...el('fl-preview-stages').children].map(node => ({name:node.textContent, state:node.dataset.state}))};
}

module.exports = async function flashProgress({rpc, evaluate, until}) {
  const options = process.argv;
  const argument = options[options.indexOf('--flash-progress-only') + 1];
  const output = options.includes('--flash-progress-only') && argument && !argument.startsWith('-') ? path.resolve(argument) : null;
  if (output) fs.mkdirSync(output, {recursive:true});
  const receipt = {simulated:true, scenarios:{}, screenshots:[]};
  async function capture(name, condition, id) {
    let current;
    await until(async () => {
      current = await evaluate('(' + view.toString() + ')()');
      return condition(current);
    }, 'flash progress: ' + name);
    const panel = id || (name.startsWith('stream') ? 'fl-stream-progress'
      : name.startsWith('preview') ? 'fl-preview-overall' : 'fl-write-partition');
    const visible = await evaluate(`(() => {
      const node = document.getElementById(${JSON.stringify(panel)});
      node.scrollIntoView({block:'center'});
      const rect = node.getBoundingClientRect();
      return node.checkVisibility() && rect.bottom > 0 && rect.top < innerHeight;
    })()`);
    assert.ok(visible, name + ' is visible in the actual dialog');
    receipt.scenarios[name] = current;
    if (output) {
      const file = name + '.png';
      const image = await rpc('Page.captureScreenshot', {format:'png'});
      fs.writeFileSync(path.join(output, file), Buffer.from(image.data, 'base64'));
      receipt.screenshots.push(file);
    }
    return current;
  }
  async function reported(task) {
    await evaluate('flashProgressFixture.current = ' + JSON.stringify(task));
  }
  const close = () => evaluate(`new Promise(resolve => {
    const dialog = document.getElementById('flash-dialog');
    if (!dialog.open) return resolve();
    dialog.addEventListener('close', () => resolve(), {once:true});
    document.getElementById('fl-close').click();
  })`);
  async function finishTask(result) {
    await evaluate(`Object.assign(flashProgressFixture.current, {state:'completed', result:${JSON.stringify(result)}})
      .flash.write_result = 'completed'`);
    await until(() => evaluate("document.getElementById('flash-dialog').dataset.taskState === 'completed'"),
      'finished task visible before moving to another job');
  }
  async function open(button = 'b-flash') {
    await evaluate(`document.querySelector('[popovertarget="flash-menu"]').click();
      document.getElementById(${JSON.stringify(button)}).click()`);
    await until(() => evaluate('document.getElementById("flash-dialog").open'), 'open selected board flash workspace');
  }
  async function reopen() {
    await close();
    const prior = await evaluate('flashProgressFixture.polls[flashProgressFixture.current.id] || 0');
    await open();
    await until(() => evaluate('(flashProgressFixture.polls[flashProgressFixture.current.id] || 0) > ' + prior),
      'reopened task accepts a fresh status from the original job');
  }
  const normal = progress => ({id:'fixture-write', kind:'flash', state:'running', flash:{write_result:'running', plan},
    progress:{phase:'writing', total, ...progress}});
  const stream = (read, write) => ({id:'fixture-stream', kind:'flash', state:'running', flash:{operation:'stream'},
    progress:{phase:write.phase, stream:{read:{phase:'streaming-image', done:read, total:64 * MiB}, write}}});

  // The real demo denies owner-only actions. Set up this read-only fixture
  // before the workbench captures fetch and loads its first permissions.
  assert.equal(await evaluate("fetch('/api/access').then(r => r.json()).then(a => a.board_recovery_authorized)"), false);
  const {identifier} = await rpc('Page.addScriptToEvaluateOnNewDocument', {
    source:'(' + installFixture.toString() + ')(' + JSON.stringify(serial) + ')',
  });
  await rpc('Page.reload');
  await until(() => evaluate(`!!document.querySelector('#b-wiring-guide') &&
    !!document.querySelector('[data-key="demo-k3"]')`), 'simulated owner and board are ready');
  await rpc('Page.removeScriptToEvaluateOnNewDocument', {identifier});
  try {
    await evaluate('document.querySelector(\'[data-key="demo-k3"]\').click()');
    await open('b-device-fast-flash');
    await until(() => evaluate("document.getElementById('fl-fast-disk').checkVisibility()"), 'system disk controls are visible');
    for (const width of [1000, 390]) {
      await rpc('Emulation.setDeviceMetricsOverride', {width, height:820, deviceScaleFactor:1, mobile:width < 500});
      const layout = await evaluate(`(() => {
        const byId = id => document.getElementById(id);
        const card = byId('fl-connect');
        const storage = card.querySelector('.fl-board-storage');
        const storageTools = byId('fl-fast-disk-tools');
        return {refreshAtHeading:!!byId('fl-discover')?.closest('.fl-board-heading'),
          diskInStorage:storage.contains(byId('fl-fast-storage')) && storage.contains(byId('fl-fast-read-disks')),
          storageToolsCollapsed:byId('fl-read-nor').hidden && storageTools.checkVisibility()
            && !storageTools.open && !byId('fl-fast-read-versions').checkVisibility(),
          maintenanceAfterStorage:storage.nextElementSibling.contains(byId('fl-identity')),
          fits:card.scrollWidth <= card.clientWidth + 1};
      })()`);
      assert.deepEqual(layout, {refreshAtHeading:true, diskInStorage:true, storageToolsCollapsed:true,
        maintenanceAfterStorage:true, fits:true});
      if (output) {
        const file = 'stream-target-' + width + '.png';
        const image = await rpc('Page.captureScreenshot', {format:'png'});
        fs.writeFileSync(path.join(output, file), Buffer.from(image.data, 'base64'));
        receipt.screenshots.push(file);
      }
    }
    await rpc('Emulation.clearDeviceMetricsOverride');
    await close();
    await evaluate(`flashProgressFixture.target = ${JSON.stringify({
      target_id:'a'.repeat(24), target_generation:'b'.repeat(24), serial, chip:'k3',
      present:true, mode:'loader', usb_link_speed:3, usb:{port_path:[2,3,1]},
      eeprom_identity_supported:true, eeprom_identity_write_supported:true
    })}`);
    await open('b-device-fast-flash');
    await until(() => evaluate("document.getElementById('fl-identity').dataset.required === 'true'"),
      'unknown USB identity is the next action');
    assert.deepEqual(await evaluate(`(() => {
      const card = document.getElementById('fl-connect');
      const identity = document.getElementById('fl-identity');
      return {expanded:identity.open, action:identity.querySelector('#fl-identity-read').checkVisibility(),
        storage:card.querySelector('.fl-board-storage').checkVisibility(),
        refresh:card.querySelector('.fl-board-heading #fl-discover').checkVisibility()};
    })()`), {expanded:true, action:true, storage:false, refresh:true});
    if (output) {
      const file = 'stream-target-verify-identity.png';
      const image = await rpc('Page.captureScreenshot', {format:'png'});
      fs.writeFileSync(path.join(output, file), Buffer.from(image.data, 'base64'));
      receipt.screenshots.push(file);
    }
    await close();
    const custom = {id:'fixture-sequence', revision:'fixture-revision', name:'测试加载器',
      script:'fastboot stage factory/u-boot.itb\nfastboot continue', files:{'factory/u-boot.itb':'a'.repeat(24)}};
    await evaluate(`flashProgressFixture.sequence = ${JSON.stringify(custom)}`);
    await rpc('Emulation.setDeviceMetricsOverride', {width:1380, height:910, deviceScaleFactor:1, mobile:false});
    await open();
    await until(() => evaluate("!document.getElementById('fl-fastboot-sequence').hidden"), 'custom workspace is available');
    await evaluate("document.getElementById('fl-cache').click()");
    await until(() => evaluate("!!document.querySelector('.is-sequence-directory')"), 'sequence directory in Downloads');
    await evaluate("document.querySelector('.is-sequence-directory > summary').click()");
    const directory = await evaluate(`(() => {
      const row = document.querySelector('.is-sequence-directory');
      const script = row.querySelector('.is-sequence-content details');
      return {name:row.querySelector('strong').textContent, path:row.querySelector('li code').textContent,
        filename:script.querySelector('summary').textContent, script:script.querySelector('pre').textContent};
    })()`);
    assert.deepEqual(directory, {name:custom.name, path:'factory/u-boot.itb', filename:'fastboot.txt', script:custom.script});
    const exported = await evaluate(`(() => {
      const original = HTMLAnchorElement.prototype.click;
      try {
        let content;
        HTMLAnchorElement.prototype.click = function () {
          content = fetch(this.href).then(response => response.text()).then(script => ({name:this.download, script}));
        };
        document.querySelector('.is-sequence-content details button').click();
        return content;
      } finally { HTMLAnchorElement.prototype.click = original; }
    })()`);
    assert.deepEqual(exported, {name:'fastboot.txt', script:custom.script});
    await evaluate("Array.from(document.querySelectorAll('.is-sequence-directory button')).find(e => e.textContent === '打开序列').click()");
    await until(() => evaluate("!document.getElementById('image-store-dialog').open && document.getElementById('fl-fastboot-sequence').open"),
      'Downloads opens the sequence on the selected board');
    const customView = await evaluate(`(() => ({
      script:document.getElementById('fl-sequence-script').value,
      file:document.querySelector('.fl-sequence-files li code')?.textContent,
      ordinaryImage:document.getElementById('fl-sources').checkVisibility(),
      ordinaryPlan:document.getElementById('fl-plan').checkVisibility(),
    }))()`);
    assert.deepEqual(customView, {script:custom.script, file:'factory/u-boot.itb', ordinaryImage:false, ordinaryPlan:false});
    if (output) {
      const file = 'custom-fastboot-workspace.png';
      await evaluate("document.getElementById('fl-fastboot-sequence').scrollIntoView({block:'nearest'})");
      const image = await rpc('Page.captureScreenshot', {format:'png'});
      fs.writeFileSync(path.join(output, file), Buffer.from(image.data, 'base64'));
      receipt.screenshots.push(file);
    }
    await close();
    await rpc('Emulation.clearDeviceMetricsOverride');
    await evaluate('flashProgressFixture.target = null');
    const now = await evaluate('Date.now()');
    await reported(normal({phase:'preparing-loader', done:0, total:0}));
    await open();
    const preparing = await capture('ordinary-preparing', s => /加载临时/.test(s.overall), 'fl-execution');
    assert.equal(preparing.main.determinate, false);
    assert.match(preparing.main.accessible, /加载临时/);
    await reported(normal({storage:'EC', partition:'EC', done:0, step_started_ms:now - 5000}));
    const ec = await capture('ordinary-ec', s => s.target === 'EC' && s.firmware[0]?.state === 'running');
    assert.match(ec.count, /已用.*预计 20 秒/);
    assert.equal(ec.partition.max, 1);
    assert.equal(ec.main.determinate, true);

    await reported(normal({...nor, partition:'uboot', done:512, partition_done:0, partition_total:3 * MiB,
      step_started_ms:now - 7000}));
    const firmware = await capture('ordinary-nor', s => s.target === 'NOR · uboot');
    assert.deepEqual(firmware.firmware.map(item => item.state), ['completed','completed','running']);
    assert.match(firmware.count, /擦除并写入/);

    const rootfs = normal({...os, partition:'rootfs', done:512 + 27 * MiB, partition_done:16 * MiB,
      partition_total:64 * MiB, bytes_per_second:4 * MiB, step_started_ms:now - 4000});
    await reported(rootfs);
    const disk = await capture('ordinary-rootfs', s => /rootfs/.test(s.target) && s.partition?.value === 16 * MiB);
    assert.equal(disk.partition.max, 64 * MiB);
    assert.match(disk.count, /25%.*\/s/);
    assert.equal(disk.main.value, 512 + 27 * MiB);
    assert.equal(disk.main.max, total);
    assert.match(disk.main.accessible, /整体写入/);
    assert.deepEqual(disk.firmware, [], 'the inactive firmware step list is removed from the meter block');

    await reopen();
    const resumed = await capture('ordinary-resumed', s => /rootfs/.test(s.target) && s.partition?.value === disk.partition.value);
    assert.deepEqual(resumed.partition, disk.partition);

    await finishTask({written_bytes:7 * MiB, payload_bytes:64 * MiB});
    const written = await capture('ordinary-completed', s => /执行结果.*已完成/.test(s.title) && /本次写入/.test(s.overall), 'fl-execution');
    assert.match(written.overall, /7\.0/);
    assert.doesNotMatch(written.overall, /64/);
    assert.equal(written.overallVisible, false);
    assert.equal(written.partition, null, 'a terminal receipt replaces prior work-in-progress meters');
    await close();

    await reported({...rootfs,id:'fixture-legacy-receipt'});
    await open();
    await until(() => evaluate("document.getElementById('fl-task-id').textContent.includes('fixture-legacy-receipt')"),
      'opened the original task before completion');
    await finishTask({payload_bytes:8 * MiB});
    const payload = await capture('ordinary-legacy-payload', s => /本次镜像载荷/.test(s.overall), 'fl-execution');
    assert.match(payload.overall, /8\.0/);
    assert.equal(payload.overallVisible, false);
    await close();

    const reading = {id:'fixture-read',kind:'flash',state:'running',flash:{operation:'nor-workspace',write_result:'not-started'},
      progress:{phase:'reading-nor', done:MiB, total:4 * MiB}};
    await reported(reading);
    await open();
    const inline = await capture('ordinary-read-storage', s => s.readStatusVisible && s.readStatus.includes('25%'), 'fl-read-status');
    assert.equal(inline.detailsOpen,true);
    assert.equal(inline.executionVisible,false);
    await evaluate("document.querySelector('#fl-storage-details > summary').click()");
    await reported({...reading, progress:{...reading.progress, done:2 * MiB}});
    await until(() => evaluate("document.getElementById('fl-read-status').textContent.includes('50%')"),
      'new read progress arrives while storage details are collapsed');
    assert.equal(await evaluate("document.getElementById('fl-storage-details').open"),false);
    await reported({...reading,state:'failed',flash:{...reading.flash,write_result:'failed'},progress:{phase:'reading-nor'}});
    const failed = await capture('ordinary-read-failed', s => /执行结果.*失败/.test(s.title), 'fl-execution');
    assert.equal(failed.readStatusVisible,false);
    assert.equal(failed.overallVisible,false);
    await close();

    const write = {phase:'writing', partition:'rootfs', done:16 * MiB, total:64 * MiB, bytes_per_second:4 * MiB};
    await reported(stream(48 * MiB, write));
    await open('b-device-fast-flash');
    const streaming = await capture('stream-parallel', s => s.stream && s.read?.value === 48 * MiB && s.write?.value === 16 * MiB);
    assert.match(streaming.readCount, /75%/);
    assert.match(streaming.writeCount, /25%/);
    assert.match(streaming.rate, /\/s.*本分区预计剩余 12 秒/);
    assert.equal(streaming.partition, null);
    assert.equal(streaming.overallVisible, false);
    await reported(stream(64 * MiB, {phase:'writing-nor', partition:'uboot', done:0, total:3 * MiB, step_started_ms:now - 6000}));
    const erase = await capture('stream-nor', s => s.stream && /NOR.*uboot/.test(s.writeTitle));
    assert.equal(erase.write.value, 0);
    assert.match(erase.readCount, /100%/);
    assert.match(erase.rate, /擦除|预计/);
    await reopen();
    const replay = await capture('stream-resumed', s => s.stream && /NOR.*uboot/.test(s.writeTitle));
    assert.equal(replay.write.value, 0);
    assert.equal(replay.read.value, replay.read.max);
    assert.equal(replay.title, 'URL 极速刷机');

    await finishTask();
    await close();
    const stages = [{phase:'checking-upload',state:'completed',estimated_seconds:2,elapsed_seconds:2},
      {phase:'checking-image-sha256',state:'completed',estimated_seconds:2,elapsed_seconds:2},
      {phase:'expanding-image',state:'running',estimated_seconds:12,elapsed_seconds:3},
      {phase:'checking-payloads',state:'pending',estimated_seconds:10},
      {phase:'checking-layout',state:'pending',estimated_seconds:5},
      {phase:'reading-payload-metadata',state:'pending',estimated_seconds:3}];
    const pendingPreview = {id:'fixture-preview', kind:'flash-preview', state:'running',
      progress:{phase:'expanding-image', done:8, total:32}};
    await reported(pendingPreview);
    await open();
    await until(() => evaluate("!document.getElementById('fl-preview-overall').hidden"), 'preview before timing arrives');
    assert.equal(await evaluate("document.getElementById('fl-overall-bar').hasAttribute('value')"), false);
    await evaluate("window.originalPreviewMeter = document.getElementById('fl-overall-bar')");
    const timedPreview = {...pendingPreview,
      flash:{preview_progress:{active:true, state:'running', sample_count:0, updated:now / 1000, stages}}};
    await reported(timedPreview);
    const preview = await capture('preview-stages', s => s.stages.length === stages.length && s.estimate.includes('估算'));
    assert.match(preview.phase, /解压/);
    assert.match(preview.stages[2].name, /解压/);
    assert.ok(await evaluate(`(() => {
      const meter = document.getElementById('fl-overall-bar');
      return meter === window.originalPreviewMeter && meter.value > 0 && meter.value < meter.max;
    })()`));
    await evaluate(`(() => {
      const timing = window.originalPreviewTiming = document.getElementById('fl-stage-timing');
      timing.open = true;
      timing.querySelector('summary').focus();
    })()`);
    await reported({...timedPreview, flash:{preview_progress:{...timedPreview.flash.preview_progress, sample_count:1}}});
    await until(() => evaluate("document.getElementById('fl-overall-text').textContent.includes('预计剩余')"), 'updated preview timing');
    assert.ok(await evaluate(`(() => {
      const timing = document.getElementById('fl-stage-timing');
      return timing === window.originalPreviewTiming && timing.open && timing.contains(document.activeElement);
    })()`));
    receipt.unexpectedWrites = await evaluate('flashProgressFixture.writes');
    assert.deepEqual(receipt.unexpectedWrites, []);
    receipt.taskReads = await evaluate('({inventories:flashProgressFixture.inventories,polls:flashProgressFixture.polls})');
    assert.ok(receipt.taskReads.inventories >= 3);
    receipt.browser = (await rpc('Browser.getVersion')).product;
    if (output) fs.writeFileSync(path.join(output, 'receipt.json'), JSON.stringify(receipt, null, 2) + '\n');
    console.log('Simulated flash progress passed: ' + Object.keys(receipt.scenarios).join(', '));
  } catch (error) {
    console.error('Flash fixture status', await evaluate(`({open:document.getElementById('flash-dialog').open,
      state:document.getElementById('flash-dialog').dataset.taskState, job:flashProgressFixture.current?.id,
      inventories:flashProgressFixture.inventories, polls:flashProgressFixture.polls, status:document.getElementById('fl-status').textContent,
      progress:(${view.toString()})()})`));
    throw error;
  } finally {
    await close();
    await evaluate('flashProgressFixture.restore()');
  }
};
