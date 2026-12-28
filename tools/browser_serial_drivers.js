'use strict';
// Real settings API and compiler, synthetic connection names and no discovery.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function serialDrivers({rpc, evaluate, click, enter, wait, clickAction, readSaved, errors, root}) {
  const output = process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root, 'build', 'settings-ui');
  fs.mkdirSync(output, {recursive:true});
  const mockMeter = fs.readFileSync(path.join(root,'examples/serial-drivers/meter.json'), 'utf8');
  const screenshot = async name => {
    await evaluate('new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(()=>r())))');
    const result = await rpc('Page.captureScreenshot',{format:'png'});
    fs.writeFileSync(path.join(output, name + '.png'), Buffer.from(result.data, 'base64'));
  };
  const button = input => click('.driver-editor>.driver-buttons ' + input);
  const download = selector => evaluate('(async()=>{const saved=URL.createObjectURL,click=HTMLAnchorElement.prototype.click;let ready; const blob=new Promise(resolve=>{ready=resolve});' +
    'try{URL.createObjectURL=value=>{ready(value);return "blob:fixture"};HTMLAnchorElement.prototype.click=()=>{};' +
    'document.querySelector(' + JSON.stringify(selector) + ').click(); return await (await blob).text();}' +
    'finally {URL.createObjectURL=saved;HTMLAnchorElement.prototype.click=click;}})()');
  const read = s => evaluate('document.querySelector(' + JSON.stringify(s) + ').value');
  const preview = '!!document.querySelector(".driver-bytes code")';
  const save = async () => {
    await clickAction('保存配置');
    await wait('document.querySelector(".settings-save-state").textContent === "已保存，待重启"');
  };
  const open = async () => {
    await click('#b-settings');
    await wait('!!document.querySelector(".settings-dialog[open]")');
    await click('#settings-tab-plugins');
    await wait('!!document.querySelector(".driver-samples")');
  };
  const close = async () => {
    await click('.settings-header button');
    await wait('!document.querySelector(".settings-dialog[open]")');
  };
  const format = value => evaluate(`(() => {
    const select = document.querySelector('#driver-format');
    select.value = ${JSON.stringify(value)};
    select.dispatchEvent(new Event('change'));
  })()`);
  const choose = async source => {
    await evaluate('(()=>{const box=document.querySelector("#driver-file"), data=new DataTransfer();' +
      'data.items.add(new File([' + JSON.stringify(source) + '],"custom.json",{type:"application/json"}));' +
      'box.files=data.files;box.dispatchEvent(new Event("change"));})()');
  };
  await click('#settings-tab-plugins');
  await wait('!!document.querySelector(".driver-samples")');
  await screenshot('drivers-new');
  assert.equal(await evaluate('document.querySelectorAll(".driver-samples button").length'), 3);
  await click('[data-driver-sample="ascii-board"]');
  await wait(preview);
  assert.equal(await read('#driver-send'), 'ON {slot}\\r\\n');
  assert.equal(await read('#driver-reply'), 'OK ON 0\\r\\n');
  await click('#driver-check');
  await wait('!!document.querySelector(".driver-match")');
  await enter('#driver-reply', 'OK ON 1\\r\\n');
  await click('#driver-check');
  await wait('!!document.querySelector(".driver-mismatch")');
  await enter('#driver-send','FAIL\\k');
  await wait('!!document.querySelector(".driver-trial [role=alert]") && document.querySelector("#driver-stage").disabled');
  await evaluate('(()=>{const old=confirm;window.confirm=()=>false;document.querySelector("#settings-tab-access").click();window.confirm=old;})()');
  assert.equal(await read('#driver-send'), 'FAIL\\k');
  await button(':first-child');
  await click('[data-driver-sample="modbus-coil"]');
  await wait(preview);
  assert.equal(await read('#driver-reply'), '01 05 00 00 FF 00 8C 3A');
  await enter('.driver-editor>.driver-fields input[type=number]', 1);
  await wait('document.querySelector("#driver-reply")?.value.startsWith("01 05 00 01")');
  await click('#driver-check');
  await wait('!!document.querySelector(".driver-match")');
  await button(':first-child');
  await choose(mockMeter.replace('{', '{"schema":1,'));
  await wait('document.querySelector(".serial-drivers [role=alert]")?.textContent.includes("重复字段")');
  assert.equal(await evaluate('!!document.querySelector(".driver-editor")'), false);
  const frame = Array(242).fill('AA').join('  ');
  const large = {...JSON.parse(mockMeter), actions:Array.from({length:32}, (_, n) =>
    ({id:'send-' + n, label:'测量' + n, format:'hex', send:frame, expect:frame}))};
  assert.ok(Buffer.byteLength(JSON.stringify(large, null, 2)) > 65536);
  assert.ok(Buffer.byteLength(JSON.stringify(large)) <= 65536);
  await choose(JSON.stringify(large));
  await wait(preview);
  const compact = await download('.driver-editor>.driver-buttons button:nth-child(2)');
  assert.deepEqual(JSON.parse(compact), large);
  assert.ok(Buffer.byteLength(compact) <= 65536);
  await button(':first-child');
  await choose(compact);
  await wait(preview);
  await button(':first-child');
  await choose(mockMeter);
  await wait(preview);
  assert.equal(await evaluate('document.querySelector("#driver-enable").checked'),false);
  await format('hex');
  await enter('#driver-send', 'A5 {slot}');
  await enter('#driver-expect', '5A');
  await wait('document.querySelector(".driver-bytes code")?.textContent === "A5 00"');
  await enter('.driver-editor>.driver-fields input[type=number]', '');
  await enter('#driver-send', 'A5');
  await wait('document.querySelector(".driver-bytes code")?.textContent === "A5"');
  assert.equal(await evaluate('!!document.querySelector(".driver-editor>.driver-fields input[type=number]")'), false);
  await button(':first-child');
  await choose(mockMeter);
  await wait(preview);
  await enter('#driver-name','Bench DMM');
  await wait(preview);
  await enter('#driver-reply', '+3.300\\n');
  await click('#driver-check');
  await wait('document.querySelector(".driver-match")?.textContent.includes("+3.300 V")');
  await screenshot('drivers-meter');
  // Reach the last control from above, as with Tab or nearest-edge scrolling.
  // Even its bottom edge should be clear of the wrapping action row.
  const checkReplyVisible = async () => {
    assert.equal(await evaluate(`(() => {
      const pane = document.querySelector('.settings-body');
      const button = document.querySelector('#driver-check');
      pane.scrollTop = 0;
      button.scrollIntoView({block:'nearest'});
      const rect = button.getBoundingClientRect();
      return button.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.bottom - 2));
    })()`), true);
  };
  await rpc('Emulation.setDeviceMetricsOverride',{width:360,height:740,deviceScaleFactor:1,mobile:true});
  await checkReplyVisible();
  await rpc('Emulation.setDeviceMetricsOverride',{width:375,height:812,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector(".driver-trial").scrollIntoView({block:"center"})');
  await screenshot('drivers-meter-mobile');
  assert.equal(await evaluate('document.querySelector(".settings-body").scrollWidth <= document.querySelector(".settings-body").clientWidth + 1'), true);
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('document.querySelector("#driver-check").textContent === "Check reply"');
  await checkReplyVisible();
  await evaluate('document.querySelector(".driver-trial").scrollIntoView({block:"center"})');
  await screenshot('drivers-meter-mobile-en');
  await rpc('Emulation.setDeviceMetricsOverride',{width:740,height:360,deviceScaleFactor:1,mobile:true});
  await checkReplyVisible();
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1360,height:1000,deviceScaleFactor:1,mobile:false});
  await click('#driver-stage');
  await wait('!!document.querySelector("[data-driver=scpi-meter]")');
  // Preserve the actual save, but lose the first read. Editing an old
  // document under the new revision would silently drop the saved driver.
  await evaluate(`(() => {
    const fetch = window.fetch;
    window.fetch = async (...args) => {
      if (!String(args[0]).endsWith('/api/settings') || (args[1]?.method || 'GET') !== 'GET') return fetch(...args);
      window.fetch = fetch;
      return new Response('temporarily unavailable', {status:503});
    };
  })()`);
  await clickAction('保存配置');
  await wait('!!document.querySelector("#settings-reload")');
  assert.equal(await evaluate('document.querySelector(".settings-layout").inert'), true);
  await click('#settings-reload');
  await wait('!!document.querySelector("[data-driver=scpi-meter]") && !document.querySelector(".settings-layout").inert');
  const binding = readSaved().documents.hardware.serial_drivers[0];
  assert.deepEqual(binding, {serial:'', port:'', enabled:false, allow_agent:false, slot:0, unit:1,
    profile:{...JSON.parse(mockMeter),name:'Bench DMM'}});
  await close(); await open();
  await click('.driver-row .driver-buttons button:nth-child(2)');
  await wait(preview);
  assert.equal(await evaluate('document.querySelector("#driver-stage").disabled'), true);
  await enter('#driver-serial', 'TEST-BOARD');
  await enter('#driver-port', 'COM93241');
  await click('#driver-stage');
  await wait('!!document.querySelector(".driver-row [data-state=installed]")');
  await save();
  assert.deepEqual(readSaved().documents.hardware.serial_drivers[0], {...binding, serial:'TEST-BOARD', port:'COM93241', enabled:true});
  await close(); await open();
  const exported = JSON.parse(await download('.driver-row .driver-buttons button:nth-child(3)'));
  assert.deepEqual(exported, binding.profile);
  await screenshot('drivers-saved');
  await click('.driver-row [data-add-wiring]');
  await wait(preview);
  assert.equal(await read('#driver-serial'), '');
  assert.equal(await read('#driver-port'), 'COM93241');
  assert.equal(await read('#driver-name'), 'Bench DMM');
  assert.equal(await evaluate('!!document.querySelector(".driver-wiring input:checked")'), false);
  await button(':first-child');
  await click('.driver-row .driver-buttons button:nth-child(2)');
  await wait('!!document.querySelector(".driver-row [data-state=disabled]")');
  await save();
  assert.equal(readSaved().documents.hardware.serial_drivers[0].enabled,false);
  await close();
  assert.deepEqual(errors, []);
  console.log('Driver UI passed: real previews and settings, three profiles, locale, simulated readings, saved wiring, export and disable.');
};
