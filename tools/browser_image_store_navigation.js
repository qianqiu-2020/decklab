'use strict';
const assert = require('node:assert/strict');

module.exports = async function imageStoreNavigation({evaluate, until}) {
  const inPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const click = selector => inPage(selector => document.querySelector(selector).click(), selector);
  const shown = (selector, expected) => until(() => inPage((selector, expected) =>
    document.querySelector(selector)?.textContent.includes(expected), selector, expected), expected);
  const act = (selector, value, event = 'change') => inPage((selector,value,event) => {
    const input = document.querySelector(selector);
    input.value = value;
    input.dispatchEvent(new Event(event,{bubbles:true}));
  }, selector,value,event);
  const chooseTab = (container,label) => inPage((container,label) => [...document.querySelectorAll(container + ' button')]
    .find(button => button.textContent === label).click(),container,label);

  await inPage(() => {
    const original = window.fetch;
    const fixture = window.imageNavigationFixture = {original, requests:[], history:[], posts:[], downloadRequests:[]};
    const directory = path => ({name:path.split('/').at(-2),path,kind:'directory'});
    const entry = (name, id) => ({id,name,size:1024,kind:'package',url:'https://images.example.test/'+name});
    const tree = {
      '':[directory('k3/')],
      'k3/':[directory('k3/version/'),directory('k3/daily/')],
      'k3/version/':[directory('k3/version/debian/')],
      'k3/version/debian/':[directory('k3/version/debian/v2.0/'),directory('k3/version/debian/v1.0/')],
      'k3/version/debian/v2.0/':[entry('Debian-GNOME-K3-v2.0.tar.gz'),entry('Debian-LXQt-K3-v2.0.tar.gz')],
      'k3/daily/':[directory('k3/daily/20261119/'),directory('k3/daily/20261120/')],
      'k3/daily/20261120/':[entry('Debian-GNOME-K3-20261120.tar.gz')],
      'k3/daily/20261119/':[entry('Debian-GNOME-K3-20261119.tar.gz')],
    };
    const catalog = entries => Response.json({entries,sources:[{id:'public'},{id:'internal'}]});
    localStorage.removeItem('decklab-image-store-views');
    window.fetch = (resource, init) => {
      const url = new URL(resource, location.href), query = Object.fromEntries(url.searchParams);
      if (init?.method === 'POST' && /\/api\/(?:artifact-delete|image-download|task-start)/.test(url.pathname)) fixture.posts.push(url.pathname);
      if (url.pathname === '/api/image-download' && fixture.testDownload) {
        const request = JSON.parse(init.body);
        fixture.downloadRequests.push(request);
        const task = {id:'fixture-recovered-download', kind:'image-download', state:'completed',
          targets:[{serial:'',connection_id:'image-downloads'}],
          result:{artifact:{id:'fixture-ready-image', name:request.name}}};
        if (fixture.delayedLookup && request.name.includes('GNOME')) {
          if (!request.lookup_only) {
            const wrong = {...task, targets:[{serial:'other-board',connection_id:'image-downloads'}]};
            return Promise.resolve(Response.json({task:wrong, request_id:request.request_id}));
          }
          if (!fixture.originalAvailable) {
            return Promise.resolve(Response.json({error:'fixture lookup unavailable'},{status:503}));
          }
        } else if (!fixture.delayedLookup && !request.lookup_only) {
          return Promise.reject(new TypeError('fixture lost submission response'));
        }
        return Promise.resolve(Response.json({task, request_id:request.request_id}));
      }
      if (url.pathname === '/api/image-library') {
        if (query.history) return new Promise(resolve => fixture.history.push(resolve));
        return Promise.resolve(Response.json({artifacts:[
          entry('Debian-GNOME-K1-v2.0.tar.gz','fixture-k1'),entry('Debian-GNOME-K3-v2.0.tar.gz','fixture-k3'),
          entry('Debian-LXQt-K3-v2.0.zip','fixture-lxqt')]}));
      }
      if (url.pathname !== '/api/image-catalog') return original(resource,init);
      fixture.requests.push(query);
      if (query.source === 'internal') return Promise.resolve(Response.json({error:'fixture mirror unavailable'},{status:503}));
      if (query.refresh && !query.path) return new Promise(resolve => {
        fixture.finishRefresh = () => resolve(catalog([entry('obsolete-result.tar.gz')]));
      });
      if (!Object.hasOwn(tree,query.path)) return Promise.resolve(Response.json({error:'unknown fixture path'},{status:404}));
      return Promise.resolve(catalog(tree[query.path]));
    };
  });

  try {
    await click('#b-image-store');
    await shown('#is-list','Debian-LXQt-K3-v2.0');
    assert.ok(await inPage(() => !document.querySelector('#is-storage')), 'demo hides station cache management');
    const initial = await inPage(() => {
      const input = imageNavigationFixture.search = document.querySelector('#is-search');
      input.focus();
      return [document.querySelector('#is-source option[value="internal"]').disabled,
        document.querySelector('#is-version').value,
        imageNavigationFixture.requests.some(query => query.path.endsWith('/v1.0/'))];
    });
    assert.deepEqual(initial,[false,'k3/version/debian/v2.0/',false]);
    await act('#is-search','GNOME','input');
    assert.deepEqual(await inPage(() => [
      imageNavigationFixture.search === document.activeElement,document.querySelector('#is-list .is-row strong').textContent,
      document.querySelectorAll('#is-list .is-row').length]),[true,'Debian-GNOME-K3-v2.0.tar.gz',1]);
    await chooseTab('#is-channel','Daily');
    await shown('#is-list','20261120');
    await act('#is-version','day:20261119');
    await shown('#is-list','20261119');

    await act('#is-source','internal');
    await shown('#is-status','fixture mirror unavailable');
    assert.equal(await inPage(() => document.querySelectorAll('#is-list .is-row').length),0);
    await act('#is-source','public');
    await shown('#is-list','20261120');
    await click('#is-refresh');
    await until(() => evaluate('!!imageNavigationFixture.finishRefresh'),'held public refresh');
    await act('#is-source','local');
    await shown('#is-list','Debian-GNOME-K1-v2.0');
    await act('#is-local-chip','K3');
    assert.equal(await inPage(() => document.querySelectorAll('#is-list .is-row').length),1);
    await evaluate('imageNavigationFixture.finishRefresh()');
    assert.deepEqual(await inPage(() => [
      document.querySelector('#is-source').value,document.querySelector('#is-local-chip').value,
      document.querySelector('#is-list .is-row strong').textContent]),['local','K3','Debian-GNOME-K3-v2.0.tar.gz']);

    await click('#is-task-history summary');
    await until(() => evaluate('imageNavigationFixture.history.length === 1'),'open history lazily');
    await click('#is-close');
    await click('#b-image-store');
    await shown('#is-list','Debian-GNOME-K3-v2.0');
    assert.deepEqual(await inPage(() => [
      document.querySelector('#is-source').value,document.querySelector('#is-search').value,
      document.querySelector('#is-local-chip').value,document.querySelector('#is-task-history').open]),['local','GNOME','K3',false]);
    await click('#is-task-history summary');
    await until(() => evaluate('imageNavigationFixture.history.length === 2'),'new open gets fresh history');
    await inPage(() => {
      imageNavigationFixture.history[1](Response.json({tasks:[{id:'fixture-new',state:'failed',
        result:{download:{name:'recent fixture task'}}}]}));
      imageNavigationFixture.history[0](Response.json({tasks:[{id:'fixture-stale',state:'failed',
        result:{download:{name:'obsolete task'}}}]}));
    });
    await shown('#is-task-list','recent fixture task');
    assert.equal(await inPage(() => !document.querySelector('#is-task-list').textContent.includes('obsolete task')),true);
    assert.deepEqual(await evaluate('imageNavigationFixture.posts'),[]);
    await inPage(() => { imageNavigationFixture.testDownload = true; });
    await act('#is-source','public');
    await shown('#is-list','下载到控制机');
    await click('#is-list .is-row button');
    await shown('#is-status','镜像已缓存在控制机');
    assert.ok(await inPage(() => {
      const [submit, lookup, duplicate] = imageNavigationFixture.downloadRequests;
      return submit && lookup && !duplicate && !submit.lookup_only && lookup.lookup_only
        && submit.request_id === lookup.request_id && submit.url === lookup.url && submit.name === lookup.name;
    }));
    await inPage(() => {
      imageNavigationFixture.delayedLookup = true;
      imageNavigationFixture.downloadRequests = [];
    });
    await chooseTab('#is-channel','版本');
    await act('#is-search','','input');
    await shown('#is-list','Debian-LXQt-K3-v2.0');
    await click('#is-list .is-row:first-child button');
    await shown('#is-status','提交结果待核对');
    const firstButton = '#is-list .is-row:first-child button';
    await shown(firstButton,'核对原下载任务');
    await click('#is-list .is-row:nth-child(2) button');
    await shown('#is-status','镜像已缓存在控制机');
    await inPage(() => {imageNavigationFixture.originalAvailable = true;});
    await click(firstButton);
    await shown(firstButton,'已缓存');
    assert.ok(await inPage(() => {
      const [submit, lookup, other, repeatLookup, duplicate] = imageNavigationFixture.downloadRequests;
      return submit && lookup && other && repeatLookup && !duplicate
        && !submit.lookup_only && !other.lookup_only && submit.url !== other.url
        && lookup.lookup_only && repeatLookup.lookup_only && submit.request_id === repeatLookup.request_id
        && submit.request_id === lookup.request_id && submit.url === repeatLookup.url && submit.name === repeatLookup.name;
    }));
    return {catalogControls:true, preservedSearchFocus:true, failuresAndSourceSwitch:true, staleCatalogSuppressed:true,
      persistedCacheFilters:true, historyReopenIgnoresStaleData:true, browsingOnly:true,
      downloadRecoveredWithoutResubmitting:true, mismatchedReceiptRetriedByReadOnlyLookup:true};
  } finally {
    await evaluate('window.fetch = imageNavigationFixture.original');
  }
};
