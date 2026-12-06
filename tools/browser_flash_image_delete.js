'use strict';

const assert = require('node:assert/strict');

module.exports = async function flashImageDelete({evaluate, rpc, flashArtifact, alternateFlashArtifact, posts}) {
  const inPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const click = selector => inPage(selector => document.querySelector(selector).click(), selector);
  async function until(expression, label) {
    for (let attempt = 0; attempt < 90; attempt++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    assert.fail(label + ' ' + JSON.stringify(await evaluate(`({
      status:document.querySelector('#fl-status').textContent,
      options:[...document.querySelector('#fl-artifact').options].map(option => option.value),
      device:document.querySelector('#fl-device').value,
      requests:imageDeletionFixture.requests
    })`)));
  }
  const choose = (selector, value) => inPage((selector, value) => {
    const field = document.querySelector(selector);
    field.value = value;
    field.dispatchEvent(new Event('change', {bubbles:true}));
  }, selector, value);
  async function openTarget(target) {
    await click('#b-flash-discover');
    await until('document.querySelector("#fl-device")?.options.length === 3', 'discover simulated USB targets');
    await choose('#fl-device', target);
    await until('document.querySelector("#fl-artifact").options.length === 3 && !document.querySelector("#fl-artifact").disabled', 'read the cached images for the selected target');
  }
  const ask = () => evaluate(`document.querySelector('#fl-image-tools').open = true;
    document.querySelector('#fl-delete').click()`);
  const answer = (index, body, status = 200) => inPage((index, body, status) =>
    imageDeletionFixture.calls[index].reply(Response.json(body, {status})), index, body, status);
  const calls = () => evaluate('imageDeletionFixture.calls.map(call => call.payload)');
  await evaluate(`(() => {
    const original = window.fetch;
    window.imageDeletionFixture = {calls:[],requests:[]};
    window.fetch = (url, options) => {
      const path = new URL(url,location.href).pathname;
      if (path.startsWith('/api/flash') || path.startsWith('/api/image')) imageDeletionFixture.requests.push(path);
      if (path === '/api/artifact-delete' && options?.method === 'POST') {
        const payload = JSON.parse(options.body);
        return new Promise(reply => imageDeletionFixture.calls.push({payload,reply}));
      }
      return original(url,options);
    };
  })()`);

  await openTarget('fixture-usb-2');
  await choose('#fl-artifact', flashArtifact.id);
  await ask();
  assert.equal(await evaluate('document.activeElement.id'), 'fl-delete-cancel');
  assert.match(await evaluate('document.querySelector("#fl-delete-name").textContent'), new RegExp(flashArtifact.sha256));
  assert.equal((await calls()).length, 0);
  await click('#fl-delete-cancel');
  assert.equal(await evaluate('document.activeElement.id'), 'fl-delete');
  assert.ok(await evaluate('document.querySelector("#fl-delete-field").hidden'));
  assert.equal((await calls()).length, 0);

  await ask();
  await click('#fl-delete-confirm');
  await until('imageDeletionFixture.calls.length === 1', 'post once for the confirmed original image');
  const first = (await calls())[0];
  assert.deepEqual([first.id,first.target_id,first.target_generation],
    [flashArtifact.id,'fixture-usb-2','fixture-generation-2']);
  await click('#fl-close');
  await click('#b-fast-flash');
  await until('document.querySelector("#flash-dialog").dataset.flow === "fast"', 'switch away while the first request is pending');
  await click('#fl-close');

  await openTarget('fixture-usb-3');
  await choose('#fl-artifact', flashArtifact.id);
  assert.ok(await evaluate('document.querySelector("#fl-delete").disabled'),
    'reopening the same cached image must keep its pending deletion locked');
  await ask();
  assert.equal((await calls()).length, 1);
  await choose('#fl-artifact', alternateFlashArtifact.id);
  await rpc('Emulation.setDeviceMetricsOverride', {width:414,height:844,deviceScaleFactor:1,mobile:true});
  await ask();
  await answer(0, {artifact:{id:flashArtifact.id,state:'deleted'}});
  await evaluate('new Promise(requestAnimationFrame)');
  assert.equal(await evaluate('document.querySelector("#fl-artifact").value'), alternateFlashArtifact.id);
  assert.ok(await inPage(removed => !Array.from(document.querySelector('#fl-artifact').options)
    .some(option => option.value === removed), flashArtifact.id), 'only the globally deleted cache entry is removed');
  assert.ok(await evaluate('!document.querySelector("#fl-delete-field").hidden'));
  assert.ok(await evaluate('!document.querySelector("#fl-status").textContent.includes("镜像已删除")'));
  assert.match(await evaluate('document.querySelector("#fl-delete-name").textContent'), new RegExp(alternateFlashArtifact.sha256));
  assert.ok(await evaluate(`(() => { const modal = document.querySelector('#flash-dialog');
    const box = modal.getBoundingClientRect();
    return box.left >= 0 && box.right <= innerWidth && modal.scrollWidth <= modal.clientWidth + 1; })()`));

  await click('#fl-delete-confirm');
  await answer(1, {error:'artifact is owned by an active task'}, 409);
  await until('document.querySelector("#fl-status").textContent.includes("镜像正在被任务使用")','show the recorded busy result');
  assert.equal(await evaluate('document.querySelector("#fl-artifact").value'), alternateFlashArtifact.id);
  await ask();
  await click('#fl-delete-confirm');
  await answer(2, {artifact:{id:alternateFlashArtifact.id,state:'deleted'}});
  await until('document.querySelector("#fl-status").textContent.includes("镜像已删除")','show the verified deletion receipt');
  assert.equal(await evaluate('document.querySelector("#fl-artifact").value'), '');
  assert.ok(await evaluate('document.querySelector("#fl-delete").disabled && document.querySelector("#fl-plan").disabled'));
  assert.deepEqual((await calls()).slice(1).map(({id,target_id,target_generation}) => [id,target_id,target_generation]),
    [1,2].map(() => [alternateFlashArtifact.id,'fixture-usb-3','fixture-generation-3']));
  assert.equal(posts.filter(url => url === '/api/artifact-delete').length, 0, 'all writes terminate in the browser fixture');
};
