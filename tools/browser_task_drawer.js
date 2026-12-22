'use strict';
const assert = require('node:assert/strict');

module.exports = async function taskDrawer({evaluate, rpc, until, saveScreenshot, boardKey, serial, otherKey, otherSerial}) {
  const inPage = (fn, ...args) => evaluate('(' + fn + ')(' + args.map(arg => JSON.stringify(arg)).join(',') + ')');
  const click = selector => inPage(selector => document.querySelector(selector).click(), selector);
  const waitText = (selector, expected) => until(() => inPage((selector, expected) =>
    document.querySelector(selector)?.textContent.includes(expected), selector, expected), expected);
  const request = async (index, expected) => {
    await until(() => inPage(index => !!drawerFixture.reads[index],index), 'task listing request ' + index);
    assert.deepEqual(await inPage(index => {
      const {query} = drawerFixture.reads[index];
      return [query.key,query.target_serial,query.offset,query.limit];
    }, index), expected);
  };
  const reply = (index, count, prefix) => inPage((index,count,prefix) => {
    const entry = drawerFixture.reads[index];
    const tasks = Array.from({length:count}, (_, offset) => ({
      id:prefix+'-'+offset, kind:'file-download', state:'completed', actor:'web',
      result:{artifact_id:prefix+'-artifact-'+offset,name:prefix+'.log',path:'/tmp/'+prefix+'.log',size:9,channel:'ssh'},
    }));
    entry.resolve(Response.json({tasks}));
  }, index,count,prefix);
  const fail = index => inPage(index => drawerFixture.reads[index].resolve(Response.json(
    {error:'fixture task listing unavailable'}, {status:503})),index);

  await inPage(() => {
    const original = window.fetch;
    const fixture = window.drawerFixture = {reads:[], detailReads:0, original};
    window.fetch = (resource, init) => {
      const url = new URL(resource, location.href);
      if (url.pathname === '/api/task' && url.searchParams.get('id') === 'session-fixture') {
        const after = Number(url.searchParams.get('commands_after'));
        const commands = Array.from({length:Math.min(fixture.session.result.command_count - after, 10)}, (_, i) => ({
          index:after+i+1, id:'command-'+(after+i+1), kind:i===0?'serial-command':'ssh-command',
          request_id:'test-'+String(after+i+1).padStart(i===0 ? 95 : 20,'0'), state:'completed',outcome:'observed',
          exit_code:0,cleanup_confirmed:true,created:fixture.session.created+after+i,
        }));
        return Promise.resolve(Response.json({task:fixture.session,command_page:{
          commands,next_after:after+commands.length,has_more:after+commands.length<fixture.session.result.command_count,
        }}));
      }
      if (url.pathname === '/api/task' && url.searchParams.get('id') === 'route-fixture') {
        fixture.detailReads++;
        return Promise.resolve(Response.json({task:fixture.detail}));
      }
      if (url.pathname !== '/api/tasks' || !url.searchParams.has('offset')) return original(resource, init);
      return new Promise(resolve => fixture.reads.push({query:Object.fromEntries(url.searchParams), signal:init?.signal, resolve}));
    };
  });

  try {
    const board = key => '#grid > .dev[data-key=' + JSON.stringify(key) + ']';
    await click(board(boardKey));
    await click('#b-tasks');
    await request(0,[boardKey,serial,'0','11']);
    assert.equal(await inPage(() => document.querySelector('#d-tasks').getAttribute('aria-busy')), 'true');
    await waitText('#task-status','正在读取任务');
    await fail(0);
    await waitText('#task-status','fixture task listing unavailable');
    await click('#task-retry');
    await request(1,[boardKey,serial,'0','11']);
    await reply(1,11,'first-page');
    await waitText('#task-page','第 1 页');
    assert.equal(await inPage(() => document.querySelectorAll('#d-tasks .task-card').length),10);
    await inPage(() => {
      drawerFixture.originalCard = document.querySelector('#d-tasks .task-card');
      const button = document.querySelector('#task-next');
      button.click();
      button.click();
    });
    await request(2,[boardKey,serial,'10','11']);
    await waitText('#task-status','正在读取任务');
    assert.deepEqual(await inPage(() => [
      drawerFixture.reads.length,document.querySelector('#task-page').textContent,
      document.querySelector('#task-next').disabled,document.querySelector('#task-prev').disabled,
      drawerFixture.originalCard === document.querySelector('#d-tasks .task-card')]), [3,'第 1 页',true,true,true]);
    await fail(2);
    await waitText('#task-status','fixture task listing unavailable');
    await waitText('#task-page','第 1 页');
    await click('#task-retry');
    await request(3,[boardKey,serial,'10','11']);
    await reply(3,3,'second-page');
    await waitText('#task-page','第 2 页');
    assert.deepEqual(await inPage(() => {
      const link = drawerFixture.oldLink = document.querySelector('#d-tasks a[download]');
      const url = new URL(link.href);
      return [document.querySelectorAll('#d-tasks .task-card').length,document.querySelector('#task-prev').disabled,
        document.querySelector('#task-next').disabled,link.download,url.pathname,Object.fromEntries(url.searchParams)];
    }), [3,false,true,'second-page.log','/api/artifact-download',{id:'second-page-artifact-0',key:boardKey,serial}]);

    await click('#task-prev');
    await request(4,[boardKey,serial,'0','11']);
    await reply(4,11,'latest');
    await waitText('#task-page','第 1 页');
    await waitText('#d-tasks','/tmp/latest.log');

    await request(5,[boardKey,serial,'0','11']);
    assert.equal(await inPage(() => document.querySelector('#task-next').disabled),false,'background polling does not block paging');
    await click(board(otherKey));
    await request(6,[otherKey,otherSerial,'0','11']);
    await reply(6,1,'different-board');
    await waitText('#d-tasks','/tmp/different-board.log');
    const stale = await inPage(() => [drawerFixture.reads[5].signal.aborted,
      drawerFixture.oldLink.dispatchEvent(new MouseEvent('click',{cancelable:true}))]);
    assert.deepEqual(stale,[true,false],'cancel the old board request and guard its download link');
    await reply(5,1,'late-result');
    assert.equal(await inPage(() => !document.querySelector('#d-tasks').textContent.includes('late-result')
      && document.querySelector('#task-pager').hidden),true);

    await click('#task-refresh');
    await request(7,[otherKey,otherSerial,'0','11']);
    await inPage(() => {
      const task = drawerFixture.detail = {id:'route-fixture', kind:'ssh-connect', state:'running', actor:'web',
        progress:{stages:[{phase:'sending-probe',at_ms:1700000000000}]}};
      drawerFixture.session = {id:'session-fixture', kind:'command-session', state:'completed', actor:'web',
        targets:[{serial:drawerFixture.reads[7].query.target_serial,connection_id:'previous-attachment'}],
        created:Math.floor(Date.now()/1000)-90, result:{command_count:12,successful_commands:12,lease_state:'released'}};
      drawerFixture.reads[7].resolve(Response.json({tasks:[task, drawerFixture.session]}));
    });
    await waitText('#d-tasks','串口');
    const history = '#d-tasks .task-command-history';
    await click('#d-tasks .task-card:nth-child(2) .task-card-actions button:first-child');
    await waitText(history, '#12 · SSH');
    await saveScreenshot?.('command-session.png');
    await click(history+' .pager button:first-child');
    await waitText(history,'#1 · 串口');
    await click(history+' .pager button:last-child');
    await waitText(history,'#11 · 串口');
    await click('#d-tasks .task-card-actions button:last-child');
    await waitText('.task-report-overview','任务通路串口');
    assert.equal(await inPage(() => document.querySelector('#diagnostics-task-technical').open), false);
    assert.doesNotMatch(await inPage(() => document.querySelector('#diagnostics-body').innerText), /任务编号|route-fixture/);
    await click('#diagnostics-task-technical summary');
    assert.match(await inPage(() => document.querySelector('#diagnostics-body').innerText), /route-fixture/);
    await inPage(() => {
      const task = drawerFixture.detail;
      task.progress.stages.push({phase:'opening-ssh-terminal',at_ms:1700000001000,endpoint:'192.0.2.4'});
      Object.assign(task,{state:'completed', result:{sid:'ssh-fixture'}});
    });
    await waitText('.task-report-overview','任务通路串口 → SSH');
    await waitText('.task-report-timeline','SSH · 192.0.2.4');
    assert.equal(await inPage(() => drawerFixture.detailReads),2,'the same detail automatically reads the final receipt');
    assert.equal(await inPage(() => document.querySelector('#diagnostics-task-technical').open), true);
    await click('#diagnostics-task-technical summary');
    await inPage(() => {
      const task = drawerFixture.detail;
      Object.assign(task,{kind:'hardware-enter-download', state:'failed', outcome:'unknown',
        request_id:'review-original-request',
        error:'board control outcome unknown; inspect the original task and board before another action',
        targets:[{serial:'DEMO-001',connection_id:'original-connection'}],
        result:{collaborator:{name:'值班同事'},control:{provider:'home-assistant',observation:'not-checked'}},
        progress:{phase:'checking-usb-identity',stages:[
          {phase:'checking-board-control-target',at_ms:1700000000000},
          {phase:'sending-board-control',at_ms:1700000001000,endpoint:'controller / slot 0'},
          {phase:'checking-usb-identity',at_ms:1700000005000},
        ]}});
    });
    await click('#diagnostics-refresh');
    await waitText('.task-report-overview','控制结果未确认');
    assert.doesNotMatch(await inPage(() => document.querySelector('#diagnostics-body').innerText), /review-original-request|board control outcome unknown/);
    await saveScreenshot?.('task-details.png');
    await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.equal(await inPage(() => {
      const dialog = document.querySelector('#diagnostics-dialog');
      return dialog.scrollWidth <= dialog.clientWidth;
    }), true, 'task details fit a phone without horizontal scrolling');
    await saveScreenshot?.('task-details-mobile.png');
    await click('#diagnostics-close');
    await waitText(history,'#12 · SSH');
    assert.equal(await inPage(selector => {
      const section = document.querySelector(selector);
      section.scrollIntoView({block:'center'});
      return section.clientWidth>0 && section.scrollWidth<=section.clientWidth &&
        section.closest('.records').clientHeight >= section.clientHeight;
    },history), true, 'command history and long request IDs fit a phone');
    await saveScreenshot?.('command-session-mobile.png');
    assert.equal(await inPage(() => {
      DeckLabUI.showTerminalStatus('识别失败');
      const close = document.querySelector('#terminal-notice-close button');
      const visible = document.querySelector('#d-status').clientHeight > 0 && close.clientWidth > 0;
      close.click();
      return visible;
    }), true, 'terminal errors remain visible while phone history hides the terminal');
    await click('#d-tasks .task-card:nth-child(2) .task-card-actions button:first-child');
    await until(() => inPage(() => !document.querySelector('.task-command-history') &&
      document.querySelector('.console-main').clientHeight > 0), 'collapse history to return to the phone terminal');

    return {requestedPageRetry:true, pagingDoesNotSkip:true, keptVisibleRows:true, visiblePolling:true,
      logDownloadScope:true, staleSelectionRejected:true, liveTaskRoutes:true, taskDetailsReadable:true, commandHistory:true};
  } finally {
    await evaluate('window.fetch = drawerFixture.original');
  }
};
