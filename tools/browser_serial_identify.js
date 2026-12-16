'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function ({evaluate, rpc, out, identifyPosts, identifyReplies, hardwarePosts}) {
  const shot = async name => {
    const image = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, 'serial-identify-' + name + '.png'), Buffer.from(image.data, 'base64'));
  };
  const inDialog = source => evaluate(`(() => {
    const dialog = document.getElementById('serial-identify-dialog');
    const button = label => [...dialog.querySelectorAll('button')].find(b => b.innerText === label);
    ${source}
  })()`);
  await evaluate("document.getElementById('b-serial-identify').click()");
  assert.ok(await inDialog(`return dialog.open && button('开始识别').disabled &&
    !dialog.querySelector(':checked') && dialog.innerText.includes('COM17');`));
  await inDialog("button('选择全部待识别串口').click()");
  assert.equal(await inDialog("return dialog.querySelectorAll(':checked').length"), 2);
  await shot('selection');
  for (let i = 0; i < 2; ++i) {
    identifyReplies.push(reply => {
      const {kind, connection_id, request_id} = identifyPosts[i];
      const success = connection_id === 'com-17';
      reply({id:'identify-' + i, kind, request_id, targets:[{connection_id}],
        state:success ? 'completed' : 'failed', result:success ? {serial:'TEST-A'} : {},
        error:success ? undefined : 'board identity could not be confirmed'});
    });
  }
  await inDialog("button('开始识别').click()");
  for (let n = 0; n < 60 && !await inDialog("return !!button('重新选择')"); n++) {
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  assert.deepEqual(identifyPosts.map(p => p.connection_id).sort(), ['com-17', 'test-unprovisioned-demo']);
  assert.equal(hardwarePosts.length, 0);
  assert.ok(await inDialog(`return dialog.innerText.includes('SN TEST-A') &&
    dialog.innerText.includes('识别失败') && button('任务详情') && !!button('重新选择');`));
  await shot('results');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:760, deviceScaleFactor:1, mobile:false});
  await evaluate("DeckLabI18n.setLocale('en')");
  assert.ok(await inDialog(`return dialog.innerText.includes('SN TEST-A') && button('Select again') &&
    dialog.scrollWidth <= dialog.clientWidth && [...dialog.querySelectorAll('li')].every(row =>
      row.scrollWidth <= row.clientWidth);`));
  await shot('en-small');
};
