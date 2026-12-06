'use strict';

// Chromium checks of normal flash preview using a fixed station and no write request.
const assert = require('node:assert/strict');

const KiB = 1024;
const MiB = KiB * KiB;
const sha = value => value.repeat(64);
const firmware = {id:'fixture-firmware', name:'Fixture-Debian-Firmware-K3.tar.gz', size:4*MiB, sha256:sha('a')};
const system = {id:'fixture-system', name:'Fixture-Debian-GNOME-K3.tar.gz', size:48*MiB, sha256:sha('b'), firmware};
const nor = {id:'NOR', component:'Firmware', size:8*MiB, capacity_verified:true, partitions:[
  {name:'fsbl', offset:8*KiB, size:16*KiB},
  {name:'env', offset:32*KiB, size:4*KiB},
  {name:'factory-data', offset:64*KiB, size:16*KiB},
]};
const oldDisk = {id:'nvme:0', name:'SSD / NVMe', size:256*MiB, capacity_source:'gpt-header', capacity_verified:true,
  partitions:[{name:'legacy-esp', offset:MiB, size:16*MiB}, {name:'legacy-rootfs', offset:17*MiB, size:64*MiB}]};
const disk = {id:'nvme:0', component:'OS', physical_device:'nvme:0', partitions:[]};
const diskWrites = [
  {component:'OS', storage:'nvme:0', target:'gpt', kind:'layout', offset:0, size:512},
  {component:'OS', storage:'nvme:0', partition:'ESP', offset:MiB, capacity:8*MiB, size:4*MiB, sha256:sha('c')},
  {component:'OS', storage:'nvme:0', partition:'rootfs', offset:9*MiB, capacity:-1, size:48*MiB, sha256:sha('d')},
];
const payloadMetadata = {storage:'nvme:0', partition:'rootfs', sha256:sha('d'),
  content:{version:'Fixture Debian 13', filesystem:{type:'ext4', label:'<b>fixture-root</b>'}, kernels:[{release:'6.18.0-fixture'}]}};
const gptWarning = 'OS: 将覆盖目标系统盘的 GPT，旧分区可能无法访问。确认新分区表后再写入包内系统分区。';
const diskOnly = {id:'fixture-plan-disk', binding_revision:7, ready:true, physical_storage:'nvme:0',
  components:[{label:'OS', name:system.name}], storage_layouts:[disk], writes:diskWrites,
  payload_metadata:[payloadMetadata], warnings:[gptWarning]};
const dual = {...diskOnly, id:'fixture-plan-dual', storage_layouts:[nor,disk], skip_ec:true,
  components:[{label:'Firmware', name:firmware.name}, ...diskOnly.components],
  writes:[{component:'Firmware', storage:'NOR', partition:'fsbl', offset:8*KiB,
    capacity:16*KiB, size:513, write_size:1024, sha256:sha('e'), write_sha256:sha('f')}, ...diskWrites],
  erase_ranges:[{component:'Firmware', storage:'NOR', offset:32*KiB, size:4*KiB}],
  warnings:['Firmware: 本次不写分区表；擦除风险限定在所选 NOR 分区内。', gptWarning],
  loader_source:'builtin', ram_loaders:[{name:'fixture-loader.itb', size:16*KiB, sha256:sha('1')}]};

module.exports = async function flashReview({evaluate, rpc, until}) {
  const click = id => evaluate(`document.getElementById(${JSON.stringify(id)}).click()`);
  const openBoard = async key => {
    await evaluate(`document.querySelector('[data-key="${key}"]').click();
      document.querySelector('[popovertarget="flash-menu"]').click();`);
    await click('b-flash');
    await until(() => evaluate(`document.getElementById('flash-dialog').open &&
      document.getElementById('fl-board-name').textContent === ${JSON.stringify(key)} &&
      flashReviewFixture.boards.at(-1) === ${JSON.stringify(key)}`), 'normal flash opens selected demo board');
  };

  await evaluate(`(() => {
    const data = ${JSON.stringify({system, firmware, oldDisk, nor, dual, diskOnly})};
    const original = window.fetch;
    const keys = ['decklab-flash-image', 'decklab-flash-task:DEMO-001', 'decklab-flash-task:DEMO-002'];
    const fixture = {original, appendScript:document.head.appendChild, boards:[], previews:[], blocked:[], failure:'',
      savedEntries:keys.map(key => [key, sessionStorage.getItem(key)])};
    window.flashReviewFixture = fixture;
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      const endpoint = url.pathname;
      const method = options?.method || (typeof input === 'object' && input.method) || 'GET';
      if (endpoint === '/api/flash-capabilities') {
        const key = url.searchParams.get('key');
        fixture.boards.push(key);
        return Promise.resolve(Response.json({supported:true, binding_revision:7, modes:['full','partitions'],
          chip:key === 'demo-k3' ? 'k3' : 'k1', artifacts:[], storages:[data.oldDisk, data.nor]}));
      }
      if (endpoint === '/api/image-library' && !url.searchParams.has('history'))
        return Promise.resolve(Response.json({artifacts:[data.system, data.firmware]}));
      if (endpoint === '/api/flash-plan' && method === 'POST') {
        const body = JSON.parse(options.body);
        fixture.previews.push(body);
        if (body.key !== 'demo-k3' || body.serial !== 'DEMO-002' || body.artifact_id !== data.system.id
            || body.mode !== 'full' || body.binding_revision !== 7 || !body.request_id || !Array.isArray(body.selections) || body.selections.length) {
          fixture.failure = 'Unexpected preview binding or image selection';
          return Promise.resolve(Response.json({error:fixture.failure}, {status:422}));
        }
        const turn = fixture.previews.length;
        if ((turn === 1 && body.firmware_artifact_id !== data.firmware.id) || (turn > 1 && body.firmware_artifact_id)) {
          fixture.failure = 'Unexpected companion selection';
          return Promise.resolve(Response.json({error:fixture.failure}, {status:422}));
        }
        if (turn === 3) return new Promise(resolve => {
          fixture.release = () => resolve(Response.json({plan:{...data.dual, id:'fixture-plan-stale'}}));
        });
        return Promise.resolve(Response.json({plan:turn === 1 ? data.dual : data.diskOnly}));
      }
      if (method === 'POST' && (endpoint === '/api/task-start' || endpoint.startsWith('/api/flash-'))) {
        fixture.blocked.push(endpoint);
        return Promise.resolve(Response.json({error:'Flash fixture blocks all mutations'}, {status:409}));
      }
      return original(input, options);
    };
  })()`);

  try {
    const flashScripts = `performance.getEntriesByType('resource').map(entry => new URL(entry.name).pathname)
      .filter(path => ['/static/flash-evidence.js','/static/flashing.js'].includes(path))`;
    assert.deepEqual(await evaluate(flashScripts), [], 'directory has not downloaded the flash workspace');
    await evaluate(`(() => {
      const fixture = flashReviewFixture;
      let first = true;
      document.head.appendChild = function (node) {
        if (node.tagName !== 'SCRIPT' || new URL(node.src).pathname !== '/static/flash-evidence.js')
          return fixture.appendScript.call(this, node);
        if (first) {
          first = false;
          queueMicrotask(() => node.dispatchEvent(new Event('error')));
        } else {
          fixture.finishLoading = () => fixture.appendScript.call(this, node);
        }
        return node;
      };
      document.querySelector('[data-key="demo-k1"]').click();
      document.getElementById('b-flash').click();
    })()`);
    await until(() => evaluate(`document.getElementById('d-status').textContent.includes('无法加载刷机工作区')`),
      'failed initial asset load exposes a retry');
    await click('b-flash');
    await until(() => evaluate(`!!flashReviewFixture.finishLoading`), 'second asset load is held');
    await evaluate(`document.querySelector('[data-key="demo-k3"]').click(); flashReviewFixture.finishLoading();`);
    await until(() => evaluate(`!!window.DeckLabFlashing`), 'workspace assets become available');
    assert.ok(await evaluate(`!document.getElementById('flash-dialog').open && !flashReviewFixture.boards.length`),
      'the delayed K1 workspace does not open or read a board after switching to K3');

    await openBoard('demo-k3');
    assert.deepEqual(await evaluate(flashScripts), ['/static/flash-evidence.js','/static/flashing.js']);
    await until(() => evaluate(`!document.getElementById('fl-cache').disabled`), 'cached image picker is ready');
    await click('fl-cache');
    await until(() => evaluate(`Array.from(document.querySelectorAll('#is-list .is-row'))
      .some(row => row.querySelector('strong')?.textContent === ${JSON.stringify(system.name)})`), 'cached OS and companion visible');
    await evaluate(`Array.from(document.querySelectorAll('#is-list .is-row'))
      .find(row => row.querySelector('strong')?.textContent === ${JSON.stringify(system.name)})
      .querySelector('.is-actions button').click()`);
    await until(() => evaluate(`!document.getElementById('image-store-dialog').open &&
      document.getElementById('fl-firmware').value === 'fixture-firmware' &&
      document.getElementById('fl-plan').checkVisibility() && !document.getElementById('fl-plan').disabled`),
    'paired-image preview is ready');
    await click('fl-plan');
    await until(() => evaluate(`document.getElementById('fl-review').checkVisibility() ||
      flashReviewFixture.failure`), 'combined NOR and disk review');

    const review = await evaluate(`(() => {
      const container = document.getElementById('fl-preview');
      const media = [...container.querySelectorAll('.fl-projection')].map(section => ({
        heading:section.querySelector('.fl-map-heading strong')?.textContent,
        content:section.textContent, warnings:[...section.querySelectorAll('.fl-risk-summary')].map(node => node.textContent),
        kinds:[...new Set([...section.querySelectorAll('.fl-map-track [data-kind]')].map(node => node.dataset.kind))],
      }));
      const loader = [...container.querySelectorAll('details')].find(node =>
        node.querySelector('summary')?.textContent.includes('临时刷机环境'));
      const details = [...container.querySelectorAll('details')].find(node => node.querySelector('summary')?.textContent === '逐项写入明细');
      loader?.querySelector('summary').click();
      details?.querySelector('summary').click();
      return {media, loader:loader?.textContent, loaderOpen:loader?.open, details:details?.textContent,
        detailsOpen:details?.open, htmlInjected:!!container.querySelector('.fl-write-content b'),
        stage:document.getElementById('fl-step-review').getAttribute('aria-current'),
        writeEnabled:document.getElementById('fl-start').checkVisibility() && !document.getElementById('fl-start').disabled,
        failure:flashReviewFixture.failure};
    })()`);
    assert.equal(review.failure, '');
    assert.equal(review.stage, 'step');
    assert.equal(review.writeEnabled, true);
    assert.deepEqual(review.media.map(section => section.heading), ['NOR', 'SSD / NVMe · nvme:0', 'EC · 控制器固件']);
    assert.deepEqual(review.media[0].kinds, ['partition', 'erase', 'write']);
    assert.deepEqual(review.media[1].kinds, ['original', 'partition', 'write']);
    assert.match(review.media[0].content, /涉及擦除\s*·\s*env/);
    assert.match(review.media[0].content, /保留\s*·\s*factory-data/);
    assert.deepEqual(review.media[0].warnings, ['仅擦除所选 NOR 分区。']);
    assert.deepEqual(review.media[1].warnings, ['覆盖 GPT 后，原分区可能无法访问。']);
    assert.match(review.media[1].content, /重写 GPT 分区表.*legacy-esp.*rootfs/);
    assert.match(review.media[2].content, /本次保留/);
    assert.equal(review.loaderOpen && review.detailsOpen, true);
    assert.match(review.loader, /DeckLab 内置.*fixture-loader\.itb/);
    assert.ok(review.loader.includes(sha('1')));
    assert.match(review.details, /载荷 513 字节，扇区尾部补零 511 字节/);
    assert.match(review.details, /擦除风险范围.*NOR · 32768/);
    assert.match(review.details, /写入范围 SHA-256/);
    assert.ok(review.details.includes(sha('f')));
    assert.ok(review.details.includes('载荷 SHA-256: ' + sha('e')));
    assert.match(review.details, /Fixture Debian 13.*ext4 · <b>fixture-root<\/b>.*6\.18\.0-fixture/);
    assert.equal(review.htmlInjected, false);

    await evaluate(`(() => {
      const map = document.querySelector('#fl-preview .fl-map-review');
      map.querySelector('summary').click();
      map.querySelector('.fl-map-legend [data-kind="partition"]').focus();
    })()`);
    assert.ok(await evaluate(`!!document.querySelector('#fl-preview .fl-map-track [data-highlight="true"]')`),
      'keyboard focus highlights the matching partition on the map');
    await evaluate(`document.activeElement.blur()`);
    assert.ok(await evaluate(`!document.querySelector('#fl-preview .fl-map-track [data-highlight="true"]')`));

    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.ok(await evaluate(`(() => {
      const review = document.getElementById('fl-review');
      return review.checkVisibility() && review.getBoundingClientRect().right <= innerWidth + 1 &&
        document.getElementById('fl-start').getBoundingClientRect().right <= innerWidth + 1;
    })()`), 'review and apply control fit the mobile viewport');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});

    await click('fl-edit');
    assert.ok(await evaluate(`document.getElementById('fl-preview').childElementCount === 0 &&
      document.getElementById('fl-start').disabled && document.getElementById('fl-setup').checkVisibility()`),
    'returning to edit clears the write confirmation');
    await evaluate(`const firmware = document.getElementById('fl-firmware');
      firmware.value = ''; firmware.dispatchEvent(new Event('change'));`);
    await click('fl-plan');
    await until(() => evaluate(`document.getElementById('fl-review').checkVisibility() &&
      flashReviewFixture.previews.length === 2`), 'OS-only review');
    assert.ok(await evaluate(`Array.from(document.querySelectorAll('#fl-preview .fl-projection')).some(section =>
      section.querySelector('.fl-map-heading strong')?.textContent === 'NOR' && section.textContent.includes('本次保留'))`),
    'the second plan preserves NOR');
    assert.doesNotMatch(await evaluate(`document.getElementById('fl-preview').textContent`),
      /fixture-loader\.itb|擦除风险范围|涉及擦除/);

    await click('fl-edit');
    await click('fl-plan');
    await until(() => evaluate(`!!flashReviewFixture.release`), 'third preview response held');
    await click('fl-close');
    await openBoard('demo-k1');
    await evaluate(`flashReviewFixture.release(); new Promise(requestAnimationFrame)`);
    assert.ok(await evaluate(`document.getElementById('flash-dialog').dataset.stage === 'setup' &&
      document.getElementById('fl-preview').childElementCount === 0 &&
      document.getElementById('fl-start').disabled`), 'delayed old plan never paints a newly selected board');
    assert.equal(await evaluate(`new Set(flashReviewFixture.previews.map(plan => plan.request_id)).size`), 3);
    assert.deepEqual(await evaluate(`flashReviewFixture.blocked`), [], 'preview never submits a write or a board operation');
  } finally {
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await evaluate(`if (document.getElementById('image-store-dialog').open) document.getElementById('is-close').click();
      if (document.getElementById('flash-dialog').open) document.getElementById('fl-close').click();
      document.getElementById('b-home').click();
      document.head.appendChild = flashReviewFixture.appendScript;
      window.fetch = flashReviewFixture.original;
      for (const [key, value] of flashReviewFixture.savedEntries) {
        if (value === null) sessionStorage.removeItem(key);
        else sessionStorage.setItem(key, value);
      }
      delete window.flashReviewFixture;`);
  }
  console.log('ok - flash scripts load on demand and retry safely; normal flash review preserves media, loader and hash evidence and drops stale plans');
};
