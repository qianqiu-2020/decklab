'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');

const {outputFiles} = buildSync({
  entryPoints:[path.join(__dirname, '../frontend/src/browser-modules/control-slots/setup-https.ts')],
  bundle:true, format:'iife', globalName:'setup', write:false,
});
const {probeSetupHTTPS, continueSetupHTTPS} = vm.runInNewContext(outputFiles[0].text + ';setup', {AbortController});
const origin = 'https://station.example.test:8443';
const proof = 'a'.repeat(64);
const ticket = 'b'.repeat(43);

function fixture(fetch) {
  const forms = [], calls = [];
  const browser = {setTimeout, clearTimeout,
    fetch(url, options) {
      calls.push({url, options});
      return fetch(url, options);
    },
    document:{
      body:{appendChild(form) { form.attached = true; }},
      createElement(tag) {
        if (tag === 'input') return {};
        assert.equal(tag, 'form');
        return {inputs:[], appendChild(input) { this.inputs.push(input); },
          submit() { assert.ok(this.attached); forms.push(this); }, remove() { this.attached = false; }};
      },
    },
  };
  return {browser, forms, calls};
}

(async () => {
  const {browser, forms, calls} = fixture(async url => Response.json(url.startsWith('https:') ? {proof} : {ticket}));
  const result = await probeSetupHTTPS(browser, origin);
  assert.equal(result.proof, proof);
  assert.equal(result.origin, origin);
  assert.equal(calls[0].url, origin + '/setup/https');
  const probe = calls[0].options;
  assert.equal(probe.credentials, 'omit');
  assert.equal(probe.referrerPolicy, 'no-referrer');
  assert.equal(probe.redirect, 'error');
  assert.equal(probe.mode, 'cors');
  assert.equal(await continueSetupHTTPS(browser, result, () => true), true);
  assert.equal(calls[1].url, '/setup/https');
  assert.equal(calls[1].options.mode, 'same-origin');
  assert.equal(calls[1].options.credentials, 'same-origin');
  assert.equal(calls[1].options.redirect, 'error');
  assert.deepEqual(JSON.parse(calls[1].options.body), {origin, proof});
  assert.equal(forms.length, 1);
  const form = forms[0];
  assert.equal(form.method, 'post');
  assert.equal(form.action, origin + '/setup/https');
  assert.equal(form.autocomplete, 'off');
  assert.deepEqual(form.inputs, [{type:'hidden', name:'ticket', value:ticket}]);
  assert.equal(form.attached, false);

  for (const response of [() => { throw new TypeError('untrusted'); },
    () => Response.json({ticket,proof}, {status:403}), () => Response.json({}),
    () => Response.json({ticket:'malformed',proof:'malformed'})]) {
    const failed = fixture(response);
    assert.equal(await probeSetupHTTPS(failed.browser, origin), null);
    assert.equal(await continueSetupHTTPS(failed.browser, result, () => true), false);
    assert.equal(failed.forms.length, 0);
  }
  let resolve, current = true;
  const stale = fixture(() => new Promise(done => { resolve = done; }));
  const pending = continueSetupHTTPS(stale.browser, result, () => current);
  current = false;
  resolve(Response.json({ticket}));
  assert.equal(await pending, false);
  assert.equal(await continueSetupHTTPS(stale.browser, result, () => current), false);
  assert.equal(stale.calls.length, 1);
  assert.equal(stale.forms.length, 0);
  const identityScript = buildSync({
    entryPoints:[path.join(__dirname, '../frontend/src/browser-modules/workbench/station-identity.ts')],
    bundle:true, format:'iife', globalName:'workbench', write:false,
  }).outputFiles[0].text;
  const {stationIdentity} = vm.runInNewContext(identityScript + ';workbench', {AbortController, URL});
  const access = {station_name:'Bench', admin_browser_session:true, setup_https_check:true,
    managed_https_origins:[origin], setup_https_origins:[origin]};
  let ready = false, dns = false;
  const live = fixture((url, options) => {
    if (url.startsWith('https:')) {
      if (!dns) throw new TypeError('dns');
      return Response.json({proof});
    }
    return Response.json(JSON.parse(options.body).check ? {verified:ready} : {ticket});
  });
  const doc = live.browser.document, element = doc.createElement;
  live.browser.location = {protocol:'http:',hostname:'127.0.0.1'};
  doc.title = 'Default';
  doc.createElement = tag => ['span','strong','button'].includes(tag)
    ? {setAttribute() {}, addEventListener(key, fn) { this[key] = fn; }} : element(tag);
  const notice = {hidden:true, replaceChildren(...children) { this.children = children; }};
  const update = stationIdentity(live.browser, notice);
  await update(access);
  assert.equal(doc.title, 'Bench · DeckLab');
  assert.ok(notice.hidden);
  dns = true;
  await update(access);
  assert.ok(notice.hidden);
  ready = true;
  await update(access);
  assert.equal(notice.hidden, false);
  assert.equal(live.forms.length, 0);
  assert.ok(live.calls.filter(c => c.options.method === 'POST').every(c => JSON.parse(c.options.body).check));
  await notice.children[3].click();
  await update(access);
  assert.ok(notice.hidden);
  assert.equal(live.forms.length, 0);
  const refresh = stationIdentity(live.browser, notice);
  await refresh(access);
  const oldClick = notice.children[2].click;
  await refresh({...access, station_name:'Renamed', managed_https_origins:[]});
  await oldClick();
  assert.equal(doc.title, 'Renamed · DeckLab');
  assert.ok(notice.hidden);
  assert.equal(live.forms.length, 0);
  await refresh(access);
  await notice.children[2].click();
  assert.equal(live.forms.length, 1);
  assert.equal(live.forms[0].action, origin + '/setup/https');
  console.log('HTTPS setup browser handoff tests passed');
})().catch(error => { console.error(error); process.exitCode = 1; });
