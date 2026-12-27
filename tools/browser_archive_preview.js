'use strict';

const assert = require('node:assert/strict');

module.exports = async function archivePreview({evaluate, rpc, until, boardKey, serial}) {
  const currentFile = 'serial-20260921.log', historicalFile = 'serial-20260920.log';
  const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
  const rowText = text => until(() => evaluate('document.querySelector("#archive-pages").textContent.includes('
    + JSON.stringify(text) + ')'), 'archive displays ' + text);
  const chooseFile = async file => {
    const selector = '#d-logs button[data-entry=' + JSON.stringify('file:' + file) + ']';
    await until(() => evaluate('!!document.querySelector(' + JSON.stringify(selector) + ')'), 'file in date catalog');
    await click(selector);
  };
  const seek = (step, event = 'input') => evaluate('(() => { const thumb = document.querySelector("#archive-position-seek");'
    + 'thumb.value = ' + JSON.stringify(String(step)) + '; thumb.dispatchEvent(new Event(' + JSON.stringify(event)
    + ', {bubbles:true})); })()');
  const runInPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');

  await runInPage((currentFile, historicalFile) => {
    const original = window.fetch;
    const fixture = window.archivePreviewFixture = {original, requests:[], seeks:{}, later:null, saves:[]};
    const aliases = new Map();
    const aliasKey = ({serial,kind,name}) => JSON.stringify([serial,kind,name]);
    const readAlias = (serial, kind, name, fallback = '') =>
      aliases.get(aliasKey({serial,kind,name})) ?? fallback;
    fixture.finishSave = (index, error = '') => {
      const {resolve, scope} = fixture.saves[index];
      if (error) resolve(Response.json({error}, {status:503}));
      else {
        const alias = scope.alias.trim();
        aliases.set(aliasKey(scope), alias);
        resolve(Response.json({alias}));
      }
    };
    if (navigator.clipboard) Object.defineProperty(navigator.clipboard, 'writeText', {
      configurable:true, value:() => Promise.reject(new DOMException('Fixture clipboard is unavailable','NotAllowedError')),
    });
    const complete = {file:currentFile, current:true, complete:true, range:{start:0,end:14000,size:14000},
      lines:Array.from({length:140}, (_, index) => ({off:100 * index,text:'already archived ' + index}))};
    const paged = (off, text, count = 1) => ({file:historicalFile, current:false,
      range:{start:off,end:off+100*count,size:100000},
      lines:Array.from({length:count}, (_, index) => ({off:off+index*100,text:text+' '+index}))});
    window.fetch = (resource, init) => {
      const url = new URL(resource, location.href);
      const query = Object.fromEntries(url.searchParams);
      if (url.pathname === '/api/access') return original(resource, init).then(async response => {
        const access = await response.json();
        fixture.access = true;
        return Response.json({...access, public_origin:location.origin});
      });
      if (url.pathname === '/api/logs') {
        return Promise.resolve(Response.json({key:query.key,current_serial_log:currentFile,
          boots:[{id:'fixture-boot',number:3,started:'2026-09-21 08:00:00',
            alias:readAlias(query.serial,'boot','fixture-boot','原启动别名')}], files:[
          {name:currentFile, date:'2026-09-21', size:14000, alias:readAlias(query.serial,'file',currentFile,'原文件别名')},
          {name:historicalFile, date:'2026-09-20', size:100000}]}));
      }
      if (url.pathname === '/api/log-alias' && init?.method === 'POST') {
        const scope = JSON.parse(init.body);
        return new Promise(resolve => fixture.saves.push({scope,resolve}));
      }
      if (url.pathname !== '/api/log' || query.view !== 'preview') return original(resource, init);
      fixture.requests.push(query);
      if (query.file === currentFile) {
        if (query.tail) return Promise.resolve(Response.json(complete));
        const next = query.after === '14000'
          ? {file:currentFile,current:true,range:{start:14000,end:14200,size:14200},
            lines:[{off:14000, text:'live message'}]}
          : {file:currentFile,current:true,lines:[]};
        return Promise.resolve(Response.json(next));
      }
      if (query.seek) return new Promise(resolve => {
        fixture.seeks[query.seek] = () => resolve(Response.json(paged(Number(query.seek),'seek ' + query.seek,100)));
      });
      if (query.off) return new Promise(resolve => {
        fixture.later = {finish:() => resolve(Response.json(paged(8000,'stale later'))), signal:init.signal};
      });
      const originalPage = paged(0,'original page',80);
      originalPage.lines[2].text = 'a+b? <tag> alpha';
      originalPage.lines[6].text = 'A+B? alpha';
      const stamp = '2026-09-20 09:28:00  ';
      const timer = 'The highlighted entry will be executed automatically in ';
      originalPage.lines[8].text = stamp + 'GNU GRUB  version 2.12';
      originalPage.lines[9].text = stamp + '*Linux'.padEnd(77) + 'UEFI Firmware Settings';
      originalPage.lines[10].text = stamp + [2,1,0].map(n => timer + n + 's.').join('     ') + '   Booting Linux';
      originalPage.lines[11].text = stamp + '*Debian GNU/LinuxAdvanced options for Debian GNU/LinuxUEFI Firmware Settings';
      return Promise.resolve(Response.json({...originalPage,next:{file:historicalFile,off:8000}}));
    };
  }, currentFile, historicalFile);
  await until(() => evaluate(`(() => {
    if (!archivePreviewFixture.access) document.dispatchEvent(new Event('visibilitychange'));
    return !!archivePreviewFixture.access;
  })()`), 'archive preview receives the station share address');

  try {
    await click('#grid > .dev[data-key=' + JSON.stringify(boardKey) + ']');
    await click('#b-records');
    await chooseFile(currentFile);
    await rowText('already archived 139');
    assert.deepEqual(await runInPage(() => {
      const request = archivePreviewFixture.requests[0];
      return [request.tail, request.complete];
    }), ['1','auto']);
    await runInPage(() => {
      archivePreviewFixture.first = document.querySelector('#archive-pages .archive-line');
      archivePreviewFixture.thumb = document.querySelector('#archive-position-seek');
    });
    await rowText('live message');
    assert.deepEqual(await runInPage(() => [
      document.querySelectorAll('#archive-pages .archive-line').length,
      archivePreviewFixture.first === document.querySelector('#archive-pages .archive-line'),
      archivePreviewFixture.thumb === document.querySelector('#archive-position-seek'),
      document.querySelector('#archive-position-seek').value]), [141,true,true,'10000']);
    await click('#archive-pages .archive-line:last-child');
    await until(() => runInPage(() => !document.querySelector('#archive-copy-fallback').hidden
      && document.querySelector('#archive-live-follow').textContent === '继续跟随'), 'row selection pauses current log follow');
    const link = await runInPage(() => Object.fromEntries(new URLSearchParams(
      new URL(document.querySelector('#archive-copy-fallback').value).hash.slice(1))));
    assert.deepEqual(link, {device:serial,log:currentFile,at:'14000'});
    assert.equal(await evaluate("document.querySelector('#archive-pages .archive-line[aria-current=true]').textContent"), 'live message');

    await seek(5000);
    await until(() => evaluate("document.querySelector('#d-archive').scrollTop > 0"), 'seek resident rows during input');
    await seek(5000,'change');
    assert.equal(await runInPage(file => archivePreviewFixture.requests.some(request => request.file === file && request.seek), currentFile), false);
    await click('#archive-live-follow');
    await until(() => evaluate("archivePreviewFixture.requests.filter(request => request.tail).length === 2"), 'resume with latest tail');

    await runInPage(() => {
      const day = document.querySelector('#d-logs > details[data-date="2026-09-20"]');
      if (!day.open) day.querySelector('summary').click();
    });
    await chooseFile(historicalFile);
    await rowText('original page 79');
    const search = (query, action = '#terminal-search-current') => runInPage((query, action) => {
      const field = document.querySelector('#terminal-search');
      field.value = query;
      field.focus();
      field.dispatchEvent(new InputEvent('input', {bubbles:true}));
      document.querySelector(action).click();
      const pages = document.querySelector('#archive-pages');
      return {
        hits:[...pages.querySelectorAll('mark.shell-search-hit')].map(hit => hit.textContent),
        row:pages.querySelector('[aria-current=true]')?.textContent,
        focused:document.activeElement === field,
        requestCount:archivePreviewFixture.requests.length,
      };
    }, query, action);
    const requestCount = await evaluate('archivePreviewFixture.requests.length');
    await evaluate("archivePreviewFixture.searchRow = document.querySelectorAll('#archive-pages .archive-line')[2]");
    assert.deepEqual(await search('a+b?'), {hits:['a+b?', 'A+B?'], row:'a+b? <tag> alpha', focused:true, requestCount});
    await click('#terminal-search-next');
    assert.equal(await evaluate("document.querySelector('#archive-pages [aria-current=true]').textContent"), 'A+B? alpha');
    assert.deepEqual(await search('<TAG>'), {hits:['<tag>'], row:'a+b? <tag> alpha', focused:true, requestCount});
    assert.deepEqual(await search('missing', '#terminal-search-next'),
      {hits:[], row:'a+b? <tag> alpha', focused:true, requestCount});
    assert.deepEqual(await search('alpha'), {hits:['alpha','alpha'], row:'A+B? alpha', focused:true, requestCount});
    assert.deepEqual(await search(''), {hits:[], row:'A+B? alpha', focused:true, requestCount});
    assert.equal(await evaluate("archivePreviewFixture.searchRow === document.querySelectorAll('#archive-pages .archive-line')[2]"
      + " && !document.querySelector('#archive-pages tag')"), true);
    const menu = () => evaluate("Array.from(document.querySelectorAll('#archive-pages .archive-grub'), n => n.textContent)");
    assert.deepEqual(await menu(), ['*Linux\n UEFI Firmware Settings',
      'The highlighted entry will be executed automatically in 2s → 0s.\nBooting Linux',
      '*Debian GNU/Linux\n Advanced options for Debian GNU/Linux\n UEFI Firmware Settings']);
    const hidden = await search('in 1s.');
    assert.deepEqual(hidden.hits, ['in 1s.']);
    assert.equal(hidden.requestCount, requestCount);
    await search('');
    const anchorTop = () => evaluate("document.querySelectorAll('#archive-pages .archive-line')[16].getBoundingClientRect().top");
    await evaluate("document.querySelectorAll('#archive-pages .archive-line')[16].scrollIntoView({block:'start'})");
    const top = await anchorTop();
    await click('#archive-grub-source');
    assert.deepEqual(await menu(), []);
    assert.ok(Math.abs(await anchorTop() - top) < 2);
    await click('#archive-grub-source');
    assert.equal((await menu()).length, 3);
    assert.ok(Math.abs(await anchorTop() - top) < 2);
    assert.equal(await evaluate("archivePreviewFixture.requests.length"), requestCount);
    await click('#archive-later');
    await until(() => evaluate('!!archivePreviewFixture.later'), 'old later page still pending');
    await evaluate("archivePreviewFixture.thumb = document.querySelector('#archive-position-seek');");
    await seek(2000);
    await until(() => evaluate("!!archivePreviewFixture.seeks[20000]"), 'drag requests the first window without release');
    await seek(6500);
    await evaluate('archivePreviewFixture.seeks[20000]()');
    await rowText('seek 20000 99');
    assert.equal(await evaluate("document.querySelector('#archive-position-seek').value"), '6500', 'first window keeps the latest pointer draft');
    await until(() => evaluate("!!archivePreviewFixture.seeks[65000]"), 'latest drag position is queued');
    await evaluate('archivePreviewFixture.seeks[65000]()');
    await rowText('seek 65000 99');
    await seek(6500,'change');
    assert.deepEqual(await runInPage(() => [
      archivePreviewFixture.requests.filter(request=>request.seek).map(request=>[request.file,request.seek,request.off]),
      document.querySelector('#archive-position-seek') === archivePreviewFixture.thumb,
      archivePreviewFixture.later.signal.aborted,
      document.querySelector('#d-in').disabled]),
      [[[historicalFile,'20000',null],[historicalFile,'65000',null]],true,true,true]);
    await evaluate('archivePreviewFixture.later.finish()');
    assert.equal(await evaluate("document.querySelector('#archive-pages').textContent.includes('stale later')"), false);

    const selectArchiveAlias = async (kind, name) => {
      const selector = '#d-logs button[data-entry=' + JSON.stringify('alias:' + kind + ':' + name) + ']';
      await until(() => evaluate('!!document.querySelector(' + JSON.stringify(selector) + ')'), 'owner can edit archive alias');
      await click(selector);
    };
    const field = '#archive-alias-name', form = '#archive-alias-form', dialog = '#archive-alias-dialog';
    const read = () => runInPage(selector => document.querySelector(selector).value, field);
    const set = value => runInPage((selector, value) => {
      const input = document.querySelector(selector);
      input.value = value;
      input.dispatchEvent(new InputEvent('input', {bubbles:true}));
    }, field, value);
    const submit = () => runInPage(selector => document.querySelector(selector).requestSubmit(), form);
    const close = () => click(dialog + ' header button');
    const saved = () => evaluate('archivePreviewFixture.saves.map(({scope}) => scope)');
    const finishSave = (index, message = '') => runInPage((index, message) =>
      archivePreviewFixture.finishSave(index, message), index, message);
    await selectArchiveAlias('boot','fixture-boot');
    assert.equal(await read(),'原启动别名');
    assert.equal(await runInPage(selector => document.activeElement.matches(selector), field), true);
    await set('新启动别名');
    await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r',unmodifiedText:'\r'});
    await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
    assert.deepEqual((await saved()).map(({key,serial,kind,name,alias}) => [key,serial,kind,name,alias]),
      [[boardKey,serial,'boot','fixture-boot','新启动别名']]);
    await finishSave(0,'模拟保存失败');
    await until(() => evaluate("document.querySelector('#archive-alias-status').textContent.includes('模拟保存失败')"), 'show file-store failure and allow retry');
    assert.equal(await read(),'新启动别名');

    await submit();
    await close();
    await selectArchiveAlias('boot','fixture-boot');
    await submit();
    assert.equal((await saved()).length, 2, 'reopening the same archive while saving must not submit it twice');
    await finishSave(1);
    await until(async () => await read() === '新启动别名', 'read back the same alias after reopening');
    await close();
    await until(() => evaluate("document.querySelector('[data-entry=\"boot:fixture-boot\"]').textContent.includes('新启动别名')"),
      'archive catalogue uses the saved alias');

    await selectArchiveAlias('file',currentFile);
    await set('原板待处理文件');
    await submit();
    const otherBoard = await runInPage(async key => (await (await fetch('/api/devices')).json()).devices
      .find(board => board.key !== key && board.state === 'online'), boardKey);
    assert.ok(otherBoard?.serial);
    await click('#grid > .dev[data-key=' + JSON.stringify(otherBoard.key) + ']');
    assert.ok(await runInPage(selector => !document.querySelector(selector).open, dialog));
    if (!await evaluate("document.querySelector('#b-records').getAttribute('aria-expanded') === 'true'")) await click('#b-records');
    await selectArchiveAlias('file',currentFile);
    assert.equal(await read(),'原文件别名');
    await set('');
    await finishSave(2,'另一块板的延迟错误');
    assert.equal(await read(),'');
    assert.equal(await evaluate("document.querySelector('#archive-alias-status').textContent"),'');
    await submit();
    assert.deepEqual((await saved()).slice(-2).map(({key,serial,kind,name,alias}) => [key,serial,kind,name,alias]), [
      [boardKey,serial,'file',currentFile,'原板待处理文件'], [otherBoard.key,otherBoard.serial,'file',currentFile,''],
    ]);
    await finishSave(3);
    await until(() => evaluate("!document.querySelector('#archive-alias-dialog').open"), 'close on successful clear');
    await until(() => runInPage(file => document.querySelector('[data-entry="file:' + file + '"]')
      ?.textContent === '查看全天日志', currentFile), 'remove alias without changing the original archive');

    return {streamAppendsWithoutReplacingRows:true, followPauseResume:true, shareOriginalByteOffset:true,
      residentSeekWithoutRequest:true, pagedSeekWhileDragging:true, stalePageDiscarded:true, readOnly:true,
      previewSearchUpdatesLiteralHighlights:true, grubHistoryTogglePreservesPosition:true,
      aliasKeyboardAndFailureRetry:true, duplicateAliasRequestBlocked:true, crossBoardAliasIsolation:true,
      aliasesUseOriginalArchiveIdentity:true};
  } finally {
    await evaluate('window.fetch = archivePreviewFixture.original');
  }
};
