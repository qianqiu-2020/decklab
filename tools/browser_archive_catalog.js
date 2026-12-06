'use strict';
// Exercise the production archive sidebar using the demo's real cross-day boot and file offsets.
const assert = require('node:assert/strict');

module.exports = async function archiveCatalog({evaluate, rpc, until}) {
  const days = '#d-logs > details.archive-day';
  const day = date => `${days}[data-date=${JSON.stringify(date)}]`;
  const bootRow = (date, id) => `${day(date)} .boot-row[data-entry=${JSON.stringify('boot:' + id)}]`;
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const text = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const waitText = (selector, expected, label) => until(async () => (await text(selector))?.includes(expected), label);
  const press = async (key, code, windowsVirtualKeyCode) => {
    const keys = {key, code, windowsVirtualKeyCode};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', ...keys,
      ...(key === 'Enter' ? {text:'\r', unmodifiedText:'\r'} : {})});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', ...keys});
  };
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const select = key => click(`#grid > .dev[data-key="${key}"]`);
  const focus = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).focus()`);
  const searchTerm = '6.18.0-demo';
  const label = 'Cross-day archive <fixture> & original';

  await evaluate(`(() => {
    const original = window.fetch;
    const fixture = window.archiveCatalogFixture = {original, catalog:{}, pending:[]};
    // Verify the visible fallback without writing the desktop clipboard.
    if (navigator.clipboard) Object.defineProperty(navigator.clipboard, 'writeText', {
      configurable:true, value:() => Promise.reject(new DOMException('Fixture exercises the visible fallback', 'NotAllowedError')),
    });
    const exec = document.execCommand;
    document.execCommand = (command, ...args) => command !== 'copy' && exec.call(document, command, ...args);
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      const key = url.searchParams.get('key');
      const delayed = url.pathname === '/api/logs' && key === fixture.delayBoard;
      if (delayed) fixture.delayBoard = '';
      const response = await original(input, options);
      if (url.pathname === '/api/access' && response.ok) {
        const access = await response.json();
        fixture.access = true;
        return Response.json({...access, public_origin:location.origin});
      }
      if (!response.ok || !['demo-k1','demo-k3'].includes(key)) return response;
      if (url.pathname === '/api/boot-search' && url.searchParams.get('q') === ${JSON.stringify(searchTerm)} && !url.searchParams.has('count')) {
        const results = await response.clone().json();
        fixture.search = results.results;
      }
      if (url.pathname !== '/api/logs') return response;
      const data = await response.json();
      const current = data.boots.find(boot => boot.id === data.current_boot);
      if (key === 'demo-k3' && current) current.alias = ${JSON.stringify(label)};
      if (key === 'demo-k1') {
        const daily = data.files.find(file => file.name === data.current_serial_log);
        if (daily) daily.alias = 'K1 catalog marker';
      }
      fixture.catalog[key] = data;
      if (delayed) return new Promise(resolve => fixture.pending.push({data, resolve}));
      return Response.json(data);
    };
  })()`);
  await until(() => evaluate(`(() => {
    if (!archiveCatalogFixture.access) document.dispatchEvent(new Event('visibilitychange'));
    return !!archiveCatalogFixture.access;
  })()`), 'archive catalog receives the station share address');

  try {
    await select('demo-k3');
    await click('#b-records');
    await until(() => evaluate(`!!archiveCatalogFixture.catalog['demo-k3'] && !!document.querySelector('${days}[open] .boot-row')`),
      'history sidebar shows the newest serial day');
    const catalog = await evaluate(`archiveCatalogFixture.catalog['demo-k3']`);
    const current = catalog.boots.find(boot => boot.id === catalog.current_boot);
    const activeFile = catalog.files.find(file => file.name === catalog.current_serial_log);
    const currentDate = activeFile.date;
    const startDate = current.started.slice(0,10);
    assert.ok(current.cross_day && currentDate > startDate);
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${days}'), item => [item.dataset.date,item.open])`),
      [[currentDate,true], [startDate,false]], 'the current day starts open and the older day remains collapsed');
    assert.equal(await text(bootRow(currentDate, current.id) + ' strong'), `启动 #${current.number} · ${label}`);
    assert.equal(await text(bootRow(currentDate, current.id) + ' span'), `跨日延续 · 起于 ${current.started}`);
    const download = await evaluate(`(() => {
      const link = document.querySelector(${JSON.stringify(day(currentDate) + ' .log-download')});
      const url = new URL(link.href);
      return {path:url.pathname, key:url.searchParams.get('key'), serial:url.searchParams.get('serial'),
        file:url.searchParams.get('file'), download:url.searchParams.get('download'), name:link.download};
    })()`);
    assert.deepEqual(download, {path:'/api/log',key:'demo-k3',serial:'DEMO-002',file:activeFile.name,download:'1',name:activeFile.name});

    const olderSummary = day(startDate) + ' > summary';
    const currentRow = bootRow(currentDate, current.id);
    const startingRow = bootRow(startDate, current.id);
    await focus(olderSummary);
    await press(' ', 'Space', 32);
    await until(() => evaluate(`!!document.querySelector(${JSON.stringify(day(startDate) + '[open]')}) &&
      !!document.querySelector(${JSON.stringify(startingRow)})`), 'Space expands the native date summary');
    assert.equal(await text(startingRow + ' span'), current.started.slice(11));
    assert.equal(await evaluate(`document.activeElement === document.querySelector(${JSON.stringify(olderSummary)})`), true);

    await evaluate(`(() => {
      const fixture = archiveCatalogFixture;
      fixture.summary = document.querySelector(${JSON.stringify(olderSummary)});
      fixture.start = document.querySelector(${JSON.stringify(startingRow)});
      fixture.current = document.querySelector(${JSON.stringify(currentRow)});
      fixture.current.focus();
      fixture.delayBoard = 'demo-k3';
      document.querySelector('#record-tab-logs').click();
    })()`);
    await until(() => evaluate('archiveCatalogFixture.pending.length === 1'), 'hold a same-board catalog refresh');
    await evaluate(`(() => {
      const {data,resolve} = archiveCatalogFixture.pending.shift();
      resolve(Response.json(data));
    })()`);
    await paint();
    assert.deepEqual(await evaluate(`(() => {
      const fixture = archiveCatalogFixture;
      return [fixture.summary === document.querySelector(${JSON.stringify(olderSummary)}),
        fixture.start === document.querySelector(${JSON.stringify(startingRow)}),
        fixture.current === document.querySelector(${JSON.stringify(currentRow)}),
        fixture.summary.parentElement.open,document.activeElement === fixture.current];
    })()`), [true,true,true,true,true], 'a same-catalog refresh retains summaries, cross-day buttons and focus');

    await press('Enter', 'Enter', 13);
    await waitText('#archive-pages',searchTerm,'open the selected current boot from the native row button');
    await until(() => evaluate(`document.querySelector(${JSON.stringify(day(currentDate) + ' > summary')})?.getAttribute('aria-current') === 'true' &&
      document.querySelector(${JSON.stringify(currentRow)})?.getAttribute('aria-current') === 'true' &&
      !document.querySelector(${JSON.stringify(startingRow)})?.hasAttribute('aria-current')`), 'selected boot highlights the chosen day only');
    assert.equal(await evaluate(`document.querySelector('#d-in').disabled && document.querySelector('#archive-live-follow').checkVisibility()`), true);

    await click('#d-tabs [data-kind="serial"]');
    await until(() => evaluate(`!document.querySelector('#d-in').disabled && !!document.querySelector(${JSON.stringify(currentRow)})`), 'return to live serial');
    await focus(day(currentDate) + ' > summary');
    await press(' ', 'Space', 32);
    await until(() => evaluate(`!document.querySelector(${JSON.stringify(day(currentDate))}).open`), 'collapse the matched day before searching');
    await evaluate(`document.querySelector('#terminal-search').value = ${JSON.stringify(searchTerm)}; document.querySelector('#terminal-search').dispatchEvent(new Event('input', {bubbles:true})); document.querySelector('#terminal-search-boots').click()`);
    await waitText('#boot-search-matches .boot-search-match mark',searchTerm,'real archive search result for the following day');
    const anchor = await evaluate(`archiveCatalogFixture.search.find(result => result.excerpt.includes(${JSON.stringify(searchTerm)}))`);
    assert.deepEqual([anchor.date,anchor.id],[currentDate,current.id]);
    await click('#boot-search-matches .boot-search-match');
    await waitText('#archive-pages [aria-current="true"] mark',searchTerm,'open the original matched line inside its boot');
    assert.equal(await evaluate(`!!document.querySelector(${JSON.stringify(day(currentDate) + '[open] > summary[aria-current="true"]')}) &&
      !!document.querySelector(${JSON.stringify(currentRow + '[aria-current="true"]')})`), true);
    await click('#archive-copy-line');
    await until(() => evaluate(`!document.querySelector('#archive-copy-fallback').hidden`), 'show the selected line’s share link');
    const hashes = await evaluate(`Object.fromEntries(new URLSearchParams(new URL(document.querySelector('#archive-copy-fallback').value).hash.slice(1)))`);
    assert.deepEqual(hashes,{device:'DEMO-002',boot:current.id,log:anchor.file,at:String(anchor.file_off)});
    await click('#boot-search-close');

    await evaluate(`archiveCatalogFixture.delayBoard = 'demo-k3'; document.querySelector('#record-tab-logs').click()`);
    await until(() => evaluate('archiveCatalogFixture.pending.length === 1'), 'hold the former board’s catalog');
    await select('demo-k1');
    await waitText('#d-logs','K1 catalog marker','show the newly selected board’s own files');
    await evaluate(`(() => {
      const {data,resolve} = archiveCatalogFixture.pending.shift();
      data.files[0].alias = 'stale archive fixture must never paint';
      resolve(Response.json(data));
    })()`);
    await paint();
    assert.match(await text('#d-logs'), /K1 catalog marker/);
    assert.doesNotMatch(await text('#d-logs'), /stale archive fixture|Cross-day archive/);
    assert.equal(await text('#d-key'), 'SN DEMO-001');

    await evaluate(`archiveCatalogFixture.filter = document.querySelector('#archive-filter');
      archiveCatalogFixture.filter.focus()`);
    await rpc('Input.insertText', {text:'K1 catalog marker'});
    await waitText('#d-logs','K1 catalog marker','filter finds the alias through the catalogue state');
    await evaluate(`archiveCatalogFixture.filter.setSelectionRange(0,2);
      archiveCatalogFixture.delayBoard = 'demo-k1'; document.querySelector('#record-tab-logs').click();
      archiveCatalogFixture.filter.focus()`);
    await until(() => evaluate('archiveCatalogFixture.pending.length === 1'), 'hold a catalogue refresh while the filter is focused');
    await evaluate(`(() => {
      const {data,resolve} = archiveCatalogFixture.pending.shift();
      resolve(Response.json(data));
    })()`);
    await paint();
    assert.equal(await evaluate(`archiveCatalogFixture.filter === document.querySelector('#archive-filter') &&
      document.activeElement === archiveCatalogFixture.filter &&
      archiveCatalogFixture.filter.value === 'K1 catalog marker' &&
      archiveCatalogFixture.filter.selectionStart === 0 && archiveCatalogFixture.filter.selectionEnd === 2`), true);

    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.ok(await evaluate(`['#d-records','#archive-filter','#d-logs > details > summary','#b-records-close'].every(selector => {
      const bounds = document.querySelector(selector).getBoundingClientRect();
      return bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth;
    })`), 'archive controls stay inside the phone viewport');
  } catch (error) {
    const state = await evaluate(`({
      active:document.activeElement?.dataset.entry || document.activeElement?.id,
      readOnly:document.querySelector('#d-in').disabled,
      previewVisible:!document.querySelector('#d-archive').hidden,
      previewRows:document.querySelector('#archive-pages').childElementCount,
      tabs:document.querySelector('#d-tabs').textContent,
    })`);
    throw new Error(error.message + ' ' + JSON.stringify(state), {cause:error});
  } finally {
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await evaluate(`(() => {
      const fixture = archiveCatalogFixture;
      window.fetch = fixture.original;
      for (const {data,resolve} of fixture.pending) resolve(Response.json(data));
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof archiveCatalogFixture === 'undefined' && document.querySelectorAll('#grid > .dev').length === 3`),
      'restore the demo workbench');
  }
  console.log('ok - archive dates, native keyboard, same-catalog focus, cross-day search and share offset, late board refresh and mobile layout');
};
