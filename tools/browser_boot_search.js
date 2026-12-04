'use strict';

const assert = require('node:assert/strict');

module.exports = async function bootSearch({evaluate, until, boardKey, serial}) {
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  const request = index => evaluate('bootSearchFixture.queries[' + index + ']');
  const hasText = (selector, pattern) => evaluate(pattern + '.test(document.querySelector(' + JSON.stringify(selector) + ')?.textContent || "")');
  const assertSummary = pattern => until(() => hasText('#boot-search-summary', pattern), 'search range ' + pattern);
  const file = 'serial-20260921.log';
  const bounds = {since:'2026-09-20T00:00:00',until:'2026-09-21T00:00:00'};

  await evaluate('(' + ((file, bounds) => {
    const original = window.fetch;
    const start = {id:'cross-day-fixture', number:3, started:'2026-09-20 23:45:00', date:'2026-09-21', file};
    const fixture = window.bootSearchFixture = {original, queries:[], logs:[]};
    window.fetch = (resource, init) => {
      const url = new URL(resource, location.href);
      const query = Object.fromEntries(url.searchParams);
      if (url.pathname === '/api/boot-search') {
        fixture.queries.push(query);
        if (query.count) return new Promise(resolve => {
          fixture.finishCount = () => resolve(Response.json({total:21}));
        });
        const results = query.since === '2026-09-19T12:00:00' || !query.recent && !query.anchor_file
          ? []
          : query.offset === '0'
            ? Array.from({length:20}, (_, index) => ({...start, file_off:1000 - index, excerpt:'panic ' + (21 - index)}))
            : query.offset === '20' ? [{...start, file_off:65, excerpt:'panic 1'}] : [];
        return Promise.resolve(Response.json(query.recent ? {results, more:true, bounds}
          : {results, more:false, ...(results.length || query.offset !== '0' ? {} : {total:0})}));
      }
      if (url.pathname === '/api/boot-log') {
        fixture.logs.push(query);
        return Promise.resolve(Response.json({file, lines:[{file, off:65, text:'panic 1'}]}));
      }
      return original(resource, init);
    };
  }).toString() + ')(' + JSON.stringify(file) + ',' + JSON.stringify(bounds) + ')');

  try {
    await click('#grid > .dev[data-key=' + JSON.stringify(boardKey) + ']');
    await evaluate("document.querySelector('#terminal-search').value = 'panic'; document.querySelector('#terminal-search').dispatchEvent(new Event('input', {bubbles:true})); document.querySelector('#terminal-search-boots').click();");
    await assertSummary(/结果 1–20.*正在统计/);
    assert.equal(await evaluate("document.querySelector('#boot-search-matches mark').textContent"), 'panic');
    assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#boot-search-matches button'), button=>button.textContent)"),
      Array.from({length:20}, (_, index) => 'panic ' + (21 - index)), 'first page maintains recent-first order');
    await until(() => evaluate("typeof bootSearchFixture.finishCount === 'function'"), 'defer counting until after a manual jump');
    const first = await request(0), count = await request(1);
    assert.deepEqual([first.key,first.serial,first.q,first.recent,first.offset,first.limit],
      [boardKey,serial,'panic','1','0','20']);
    assert.deepEqual([count.count,count.anchor_file,count.anchor_off,count.since,count.until],
      ['1',file,'1000',bounds.since,bounds.until]);

    await evaluate("document.querySelector('#boot-search-page').value = '6'; document.querySelector('#boot-search-pager').requestSubmit();");
    await assertSummary(/无匹配/);
    assert.equal((await request(2)).offset, '100');
    await evaluate('bootSearchFixture.finishCount()');
    await assertSummary(/页码 2 \/ 2.*结果 21–21 \/ 21/);
    const last = await request(3);
    assert.deepEqual([last.offset,last.anchor_file,last.anchor_off,last.since,last.until],
      ['20',file,'1000',bounds.since,bounds.until]);
    assert.deepEqual(await evaluate("['#boot-search-page','#boot-search-prev','#boot-search-next'].map(selector=>document.querySelector(selector)).flatMap(element=>element.type==='number'?[element.value,element.max]:[element.disabled])"),
      ['2','2',false,true]);
    await click('#boot-search-matches button');
    await until(() => hasText('#archive-pages [aria-current="true"] mark', /panic/), 'open the highlighted original archive line');
    const originalLine = await evaluate('bootSearchFixture.logs[0]');
    assert.deepEqual([originalLine.id,originalLine.file,originalLine.off,await evaluate("document.querySelector('#d-in').disabled")],
      ['cross-day-fixture',file,'65',true]);

    await evaluate("document.querySelector('#boot-search-since').value = '2026-09-19T12:00:00'; document.querySelector('#boot-search-filter').requestSubmit();");
    await assertSummary(/无匹配 · 共 0 页/);
    const filtered = await request(4);
    assert.deepEqual([filtered.since,filtered.until,filtered.recent,filtered.offset],
      ['2026-09-19T12:00',bounds.until.slice(0,-3),undefined,'0']);
    await click('#boot-search-reset-time');
    await until(() => request(5), 'unfiltered archive search');
    const reset = await request(5);
    assert.deepEqual([reset.since,reset.until,reset.recent,reset.offset], [undefined,undefined,undefined,'0']);
    await click('#boot-search-close');
    assert.equal(await evaluate("document.querySelector('#boot-search-results').hidden"), true);
    return {firstPageBeforeCount:true, deferredJumpClamps:true, anchorRetained:true, anchoredReadOnlyPreview:true, timeFilters:true, absoluteLatestFirst:true};
  } finally {
    await evaluate('window.fetch = bootSearchFixture.original');
  }
};
