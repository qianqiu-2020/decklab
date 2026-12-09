'use strict';

const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

const fileSize = 1024 * 1024 + 17;
const sha = bytes => crypto.createHash('sha256').update(bytes).digest('hex');
const uploadDigest = sha(Buffer.alloc(fileSize, 65));
const downloadBytes = Buffer.from('a simulated board download\n');
const downloadDigest = sha(downloadBytes);

function fixture() {
  const requests = [], tasks = new Map(), blocked = new Map();
  let artifact, sequence = 0;
  function hold(endpoint) {
    const gate = {};
    blocked.set(endpoint, gate);
    return gate;
  }
  function respond(endpoint, callback) {
    const gate = blocked.get(endpoint);
    if (!gate) return callback();
    blocked.delete(endpoint);
    gate.release = callback;
  }
  function serve(req, res, url, json) {
    const endpoint = url.pathname.slice('/api/'.length);
    if (endpoint === 'capabilities') {
      respond(endpoint, () => json({file_transfer:{channels:['serial','adb','ssh'], automatic_fallback:false,
        channel_parameter:'channel', copy_channel_parameters:['source_channel','destination_channel']}}));
      return true;
    }
    if (req.method === 'GET') {
      if (endpoint === 'tasks' && url.searchParams.get('category') === 'file-transfer') {
        const serial = url.searchParams.get('target_serial');
        requests.push({endpoint, query:Object.fromEntries(url.searchParams)});
        json({tasks:[...tasks.values()].reverse().filter(task => task.targets.some(t => t.serial === serial))});
        return true;
      }
      if (endpoint === 'artifact-download') {
        requests.push({endpoint, query:Object.fromEntries(url.searchParams)});
        res.setHeader('Content-Type','application/octet-stream');
        res.setHeader('X-Checksum-SHA256',downloadDigest);
        res.end(downloadBytes);
        return true;
      }
      const task = tasks.get(url.searchParams.get('id'));
      if (endpoint !== 'task' || !task) return false;
      requests.push({endpoint, query:Object.fromEntries(url.searchParams)});
      respond(endpoint, () => json({task}));
      return true;
    }
    if (req.method !== 'POST' || !['artifact-create','artifact-append','artifact-seal','artifact-delete',
      'task-start','task-cancel'].includes(endpoint)) return false;
    let data = '';
    req.on('data', chunk => { data += chunk; });
    req.on('end', () => {
      const {data_b64, ...body} = JSON.parse(data);
      assert.match(req.headers['x-decklab-client-id'], /^[a-f0-9]{32}$/, 'browser tab owns its request scope');
      assert(!Object.hasOwn(body, 'client_id'), 'tab scope stays out of the operation payload');
      const bytes = data_b64 === undefined ? null : Buffer.from(data_b64, 'base64');
      const record = {endpoint, body, ...(bytes && {chunkSize:bytes.length})};
      requests.push(record);
      respond(endpoint, () => {
        if (endpoint === 'artifact-create') {
          artifact = {id:'upload-' + ++sequence, chunks:[], received:0};
          return json({artifact:{id:artifact.id}});
        }
        if (endpoint === 'task-start') {
          const id = 'transfer-' + ++sequence;
          const task = {id, kind:body.kind, request_id:body.request_id, state:'running', progress:{done:0, total:fileSize}};
          const result = {path:body.path, size:fileSize, sha256:uploadDigest, channel:body.channel,
            source_channel:body.source_channel, destination_channel:body.destination_channel};
          if (body.kind === 'file-download') Object.assign(result, {artifact_id:'download-alias', name:'result.bin',
            size:downloadBytes.length, sha256:downloadDigest});
          const targets = [{serial:body.serial, connection_id:body.connection_id}];
          if (body.to_serial) targets.push({serial:body.to_serial, connection_id:body.to_connection_id});
          if (body.kind === 'file-copy') result.transfer = {
            source:{device:body.key, serial:body.serial, path:body.path, channel:body.source_channel,
              bytes:fileSize, verified_bytes:fileSize, state:'complete'},
            destination:{device:body.to_key, serial:body.to_serial, path:body.to_path, channel:body.destination_channel,
              bytes:fileSize, verified_bytes:fileSize, state:'complete'}
          };
          tasks.set(id, {...task, state:'completed', actor:'web', targets, result});
          return json({task});
        }
        if (endpoint === 'task-cancel') return json({ok:true});
        assert.equal(body.id, artifact.id);
        if (endpoint === 'artifact-append') {
          assert.equal(body.offset, artifact.received);
          artifact.chunks.push(bytes);
          artifact.received += bytes.length;
          return json({artifact:{received:artifact.received}});
        }
        if (endpoint === 'artifact-seal') {
          assert.equal(sha(Buffer.concat(artifact.chunks)), uploadDigest);
          return json({artifact:{id:artifact.id, size:artifact.received, sha256:uploadDigest}});
        }
        if (endpoint === 'artifact-delete') {
          artifact = null;
          return json({ok:true});
        }
      });
    });
    return true;
  }
  return {serve, hold, requests, tasks};
}

async function run({evaluate,rpc,out,fixtures,posts,mock}) {
  const board = fixtures.find(d => d.key === 'milkv2'), other = fixtures.find(d => d.key === 'musepi2');
  const scope = {key:board.key, serial:board.serial, actor:'web'}, source = {...scope, connection_id:board.connection_id};
  const el = id => 'document.getElementById(' + JSON.stringify(id) + ')';
  const click = id => evaluate(el(id) + '.click()');
  const value = id => evaluate(el(id) + '.value');
  const status = () => evaluate(el('ft-status') + '.textContent');
  const change = (id, v) => evaluate(`(() => {const e=${el(id)}; e.value=${JSON.stringify(v)};
    e.dispatchEvent(new Event('input',{bubbles:true})); e.dispatchEvent(new Event('change',{bubbles:true}));})()`);
  const records = name => mock.requests.filter(r => r.endpoint === name);
  async function until(test, label) {
    for (let i=0; i<150; i++) {
      if (await test()) return;
      await new Promise(r => setTimeout(r,40));
    }
    throw new Error('Timed out waiting for ' + label + ' · ' + await status());
  }
  const waitText = text => until(async () => (await status()).includes(text), text);
  const armFile = () => evaluate(`(() => {
    const transfer = new DataTransfer();
    transfer.items.add(new File([new Uint8Array(${fileSize}).fill(65)], 'browser.bin'));
    const input = ${el('ft-file')}; input.files=transfer.files;
    input.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  const open = async key => {
    await evaluate("document.querySelector('[data-key=" + JSON.stringify(key) + "]').click()");
    await click('b-file-transfer');
    await until(() => evaluate(el('file-transfer-dialog') + '.open'), 'open file transfer from the board toolbar');
    assert.equal(await evaluate(el('file-transfer-dialog') + '.matches(":modal")'), false);
  };
  assert.deepEqual(await evaluate(`['DeckLabFileTransfer','DeckLabDesktop','DeckLabImageStore','DeckLabImageWorkspaces']
    .filter(name => window[name])`), []);
  async function fields(mode, expected) {
    await change('ft-mode', mode);
    const visible = await evaluate(`['local','source','target','target-device','destination-channel','overwrite']
      .filter(name => !document.querySelector('#ft-' +name+ '-field').hidden)`);
    assert.deepEqual(visible, expected);
  }
  const shots = [];
  async function record(name) {
    const {data} = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, name + '.png'), Buffer.from(data,'base64'));
    shots.push(name);
  }
  await open(board.key);
  await fields('upload', ['local','target','overwrite']);
  assert.equal(await value('ft-channel'), 'serial');
  await click('ft-start');
  await waitText('绝对路径');
  assert.equal(mock.requests.length, 0);
  await armFile();
  assert.equal(await value('ft-target'), '/tmp/browser.bin');
  await change('ft-channel','adb');
  await click('ft-overwrite');
  await evaluate(`${el('ft-channel')}.value='serial'; ${el('ft-target')}.value='/tmp/unsent.bin';
    ${el('ft-overwrite')}.checked=false;`);
  await evaluate(el('ft-start') + '.click();' + el('ft-start') + '.click()');
  await waitText('上传完成');
  assert.deepEqual(records('artifact-create')[0].body, {...scope, name:'browser.bin', size:fileSize});
  assert.deepEqual(records('artifact-append').map(r => [r.body.offset,r.chunkSize]), [[0,1048576],[1048576,17]]);
  function taskIntent(index) {
    const {request_id, ...body} = records('task-start')[index].body;
    assert.match(request_id, /^[a-f0-9]{32}$/);
    return body;
  }
  assert.equal(records('task-start').length,1);
  assert.deepEqual(taskIntent(0), {...source, kind:'file-upload', channel:'adb', path:'/tmp/browser.bin',
    artifact_id:records('artifact-seal')[0].body.id, overwrite:true});
  await record('01-upload-verified');

  await fields('download',['source']);
  await change('ft-source','/tmp/result.bin');
  await change('ft-channel','ssh');
  await click('ft-start');
  await waitText('下载已校验');
  const link = await evaluate(`(() => {const a = ${el('ft-status')}.querySelector('a[download]'); return {href:a.href, name:a.download};})()`);
  assert.equal(link.name,'result.bin');
  assert.deepEqual(Object.fromEntries(new URL(link.href).searchParams), {id:'download-alias', key:board.key, serial:board.serial});
  assert.deepEqual(await evaluate(`(async () => {const r=await fetch(${JSON.stringify(link.href)});return [await r.text(),r.headers.get('X-Checksum-SHA256')];})()`),
    [downloadBytes.toString(), downloadDigest]);
  assert.deepEqual(taskIntent(1), {...source, kind:'file-download',channel:'ssh',path:'/tmp/result.bin'});
  await record('02-scoped-download');

  await fields('copy',['source','target','target-device','destination-channel','overwrite']);
  const destinations = await evaluate(`Array.from(${el('ft-target-device')}.options, o=>o.value)`);
  assert.ok(destinations.includes(other.key));
  assert.ok(!destinations.includes(board.key) && !destinations.includes('riscv-118'));
  await change('ft-target-device',other.key);
  await change('ft-channel','adb');
  await change('ft-destination-channel','ssh');
  await change('ft-target','/tmp/copy.bin');
  await click('ft-start');
  await waitText('板间复制完成');
  assert.deepEqual(taskIntent(2), {...source,kind:'file-copy',source_channel:'adb',destination_channel:'ssh',
    path:'/tmp/result.bin',to_key:other.key,to_serial:other.serial,to_connection_id:other.connection_id,to_path:'/tmp/copy.bin',overwrite:true});
  await record('03-mixed-channel-copy');
  await click('ft-history');
  await until(() => evaluate("!!document.querySelector('#ft-review-list button')"), 'board-scoped transfer history');
  assert.equal(records('tasks').at(-1).query.target_serial, board.serial);
  await evaluate("document.querySelector('#ft-review-list button').click()");
  await until(() => evaluate(el('ft-review-record') + '.textContent.includes(' + JSON.stringify(uploadDigest) + ')'), 'verified copy receipt');
  assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#ft-review-endpoints code'), e => e.textContent)"),
    ['/tmp/result.bin','/tmp/copy.bin']);
  assert.match(await evaluate(el('ft-review-details') + '.textContent'), /ADB.*SSH/s);
  await record('04-copy-inspection');
  await click('ft-review-close');

  await fields('upload', ['local','target','overwrite']);
  await armFile();
  const append = mock.hold('artifact-append');
  await click('ft-start');
  await until(() => !!append.release,'first upload block awaiting acknowledgement');
  await click('ft-cancel');
  append.release();
  await until(() => records('artifact-delete').length === 1,'cancelled upload removes only its staged artifact');
  await waitText('取消');
  await until(() => evaluate('!' + el('ft-start') + '.disabled'), 'start enabled after cancellation');
  assert.equal(records('task-start').length,3);
  assert.notEqual(records('artifact-delete')[0].body.id,records('artifact-seal')[0].body.id);
  await record('05-cancel-staging');

  await fields('download',['source']);
  await change('ft-channel','serial');
  const start = mock.hold('task-start'), poll = mock.hold('task'), cancel = mock.hold('task-cancel');
  await click('ft-start');
  await until(() => !!start.release,'download submitted before cancellation');
  await click('ft-close');
  await open(other.key);
  assert.ok((await evaluate(el('ft-board')+'.textContent')).includes(board.key), 'running task retains original board');
  await click('ft-cancel');
  assert.equal(records('task-cancel').length,0);
  start.release();
  await until(() => !!cancel.release && !!poll.release,'known task receives one cancel');
  await click('ft-cancel');
  const taskId = records('task').at(-1).query.id;
  assert.deepEqual(records('task-cancel').map(r => r.body), [{key:board.key, actor:'web', id:taskId}]);
  Object.assign(mock.tasks.get(taskId), {state:'cancelled', error:'fixture transfer cancelled'});
  poll.release();
  await waitText('cancelled');
  await click('ft-close');
  await open(other.key);
  await fields('download',['source']);
  await change('ft-source','/tmp/next.bin');
  const next = mock.hold('task');
  await click('ft-start');
  await until(() => !!next.release,'new operation on another board');
  const beforeLate = await status();
  const cancelCount = () => evaluate("performance.getEntriesByType('resource').filter(e=>new URL(e.name).pathname === '/api/task-cancel').length");
  const count = await cancelCount();
  cancel.release();
  await until(async () => await cancelCount() > count, 'old cancellation acknowledgement arrives');
  assert.equal(await status(),beforeLate);
  next.release();
  await waitText('下载已校验');
  assert.ok((await evaluate(el('ft-status') + '.querySelector("a").href')).includes('key=' + other.key));
  assert.equal(records('task-start').length,5);
  assert.equal(new Set(records('task-start').map(({body}) => body.request_id)).size,5);
  assert.deepEqual(posts.filter(p=>p.startsWith('/api/file-transfer/') || p === '/api/session-send'),[]);
  await record('06-late-cancellation-new-board');
  await change('ft-channel','ssh');
  const capability = mock.hold('capabilities');
  await click('ft-start');
  await until(() => !!capability.release, 'capability choice is still pending');
  await click('ft-cancel');
  capability.release();
  await until(() => evaluate('!' + el('ft-start') + '.disabled'), 'preparation cancelled');
  assert.equal(records('task-start').length,5, 'cancelling capability discovery must not submit a task');
  await record('07-cancel-capability-check');
  fs.writeFileSync(path.join(out,'transfer-receipt.json'), JSON.stringify({browser:(await rpc('Browser.getVersion')).product,
    shots,uploadSha256:uploadDigest,downloadSha256:downloadDigest,requests:mock.requests},null,2)+'\n');
  console.log('Passed browser file transfer modes, chunk integrity, board scopes and late cancellation.');
}
module.exports = {fixture,run};
