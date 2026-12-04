'use strict';
// Exercise the command views from a real browser against the closed Demo shell.
const assert = require('node:assert/strict');

module.exports = async function commandLists({evaluate, rpc, until}) {
  const first = 'echo "command & <fixture>"';
  const second = "echo 'next   command'";
  const openBoard = key => click(`#grid > .dev[data-key="${key}"]`);
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const text = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const openTool = async selector => { await click('#terminal-tools-trigger'); await click(selector); };
  const historyRows = '#d-command-history > .command-history-item';
  const liveRows = '#d-command-nav > .command-nav-item';
  const chips = '#d-commands > .command-chip';
  const bootedTerminal = `Array.from({length:commandListFixture.term.buffer.active.length}, (_,i) =>
    commandListFixture.term.buffer.active.getLine(i).translateToString(true))`;
  const originalHistory = '/api/commands?key=demo-k3&serial=DEMO-002&view=history&limit=30';
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');

  await evaluate(`(() => {
    const Base = window.Terminal;
    const fixture = window.commandListFixture = {fetch:window.fetch, writes:0, requests:[], pending:[]};
    window.Terminal = class extends Base {
      constructor(...args) { super(...args); fixture.term = this; }
    };
  })()`);
  try {
    await openBoard('demo-k3');
    await until(() => evaluate(`!!commandListFixture.term && ${bootedTerminal}.some(line => line.includes('root@demo-k3:~#')) &&
      !document.querySelector('#d-in').disabled`), 'live prompt on the simulated K3 serial port');
    let repeats = 0;
    for (const command of [first, first, second]) {
      repeats = command === first ? repeats + 1 : 1;
      await evaluate(`commandListFixture.term.paste(${JSON.stringify(command + '\r')})`);
      await until(() => evaluate(`${bootedTerminal}.filter(line => line.endsWith(${JSON.stringify('root@demo-k3:~# ' + command)})).length === ${repeats}`),
        'the shell echoes ' + command);
    }
    // Source metadata and the clicked byte offset come from the demo's actual captured serial log.
    await until(() => evaluate(`(async () => {
      const result = await (await fetch(${JSON.stringify(originalHistory)})).json();
      const first = result.commands?.find(row => row.command === ${JSON.stringify(first)});
      const second = result.commands?.find(row => row.command === ${JSON.stringify(second)});
      if (!first || first.repeat_count !== 2 || !second) return false;
      commandListFixture.captured = [second, first];
      return true;
    })()`), 'two adjacent shell echoes grouped in the real archive');
    const capture = await evaluate('commandListFixture.captured[1]');
    assert.equal(capture.kind, 'serial');
    assert.ok(Number.isSafeInteger(capture.off) && capture.file);

    await evaluate(`(() => {
      const fixture = commandListFixture;
      const original = fixture.fetch;
      const history = [{command:'echo "SSH <fixture>"',kind:'ssh',repeat_count:4,at:'2026-01-02 03:04:05'},
        {command:'echo adb-fixture',kind:'adb',repeat_count:1,at:'2026-01-02 03:04:04'},
        ...Array.from({length:28}, (_,i) => ({command:'echo sample-' + i,kind:'serial',repeat_count:1,at:'2026-01-01 12:01:02'}))];
      window.fetch = (input, options) => {
        const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
        if (url.pathname === '/api/session-send') fixture.writes++;
        if (url.pathname === '/api/log' && url.searchParams.get('view') === 'preview') {
          fixture.preview = Object.fromEntries(url.searchParams);
        }
        if (url.pathname === '/api/commands' && url.searchParams.get('view') === 'history') {
          const query = Object.fromEntries(url.searchParams);
          fixture.requests.push(query);
          if (query.key === 'demo-k1') return Promise.resolve(Response.json({total:1,
            commands:[{command:'echo other-board',kind:'serial',repeat_count:1,at:'2026-01-01 12:01:02'}]}));
          if (fixture.holdHistory) return new Promise(resolve => fixture.pending.push(resolve));
          return Promise.resolve(Response.json({total:32, commands:query.offset === '0' ? history : fixture.captured}));
        }
        if (url.pathname === '/api/commands' && fixture.holdSameBoard && url.searchParams.get('key') === 'demo-k3') {
          return new Promise(resolve => fixture.pending.push(resolve));
        }
        return original(input, options);
      };
    })()`);

    await openTool('#b-command-nav');
    assert.equal(await text('#command-nav-count'), '3 条');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${liveRows}'), item => [
      item.querySelector('.command-nav-number').textContent, item.querySelector('strong').textContent, item.querySelector('small').textContent])`),
    [['01', first, 'root@demo-k3:~#'], ['02', first, 'root@demo-k3:~#'], ['03', second, 'root@demo-k3:~#']]);
    await click(liveRows + ':first-child');
    assert.equal(await evaluate('commandListFixture.term.getSelection()'), first);
    await evaluate(`commandListFixture.next = document.querySelector('#command-nav-next'); commandListFixture.next.focus();`);
    assert.equal(await evaluate('document.activeElement === commandListFixture.next'), true);
    await click('#command-nav-next');
    assert.equal(await text(liveRows + '.on .command-nav-number'), '02');
    assert.equal(await evaluate('document.activeElement === commandListFixture.next'), true);
    await click('#command-nav-next');
    assert.equal(await text(liveRows + '.on strong'), second);
    assert.equal(await evaluate('commandListFixture.term.getSelection()'), second);
    await click('#command-nav-prev');
    assert.equal(await text(liveRows + '.on .command-nav-number'), '02');
    await click('#b-records-close');
    await evaluate('commandListFixture.next.click()');
    assert.equal(await text(liveRows + '.on .command-nav-number'), '02', 'an already queued click cannot move the hidden view');
    await openTool('#b-command-nav');
    assert.equal(await evaluate("document.querySelector('#command-nav-next') === commandListFixture.next"), true);

    const page = (position, prev, next) => evaluate(`(() => {
      const position = document.querySelector('#command-history-position');
      return !document.querySelector('#command-history-pager').hidden && position.textContent === ${JSON.stringify(position)} &&
        document.querySelector('#command-history-prev').disabled === ${prev} && document.querySelector('#command-history-next').disabled === ${next};
    })()`);
    await until(() => page('1–30 / 32', true, false), 'first archived command page');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${historyRows}')).slice(0,2).map(item => [
      item.querySelector('code').textContent, item.querySelector('.command-history-source').textContent,
      item.querySelector('.command-use-count')?.textContent || '', item.querySelector('time').textContent])`), [
      ['echo "SSH <fixture>"', 'SSH', '×4', '2026-01-02 03:04:05'], ['echo adb-fixture', 'ADB', '', '2026-01-02 03:04:04'],
    ]);
    await click('#command-history-next');
    await until(() => page('31–32 / 32', false, true), 'older archived command page');
    await click('#command-history-prev');
    await until(() => page('1–30 / 32', true, false), 'newer archived command page');
    await click('#command-history-next');
    await until(() => page('31–32 / 32', false, true), 'return to the older archived command page');
    assert.equal(await text(historyRows + ':last-child .command-text'), first);
    assert.equal(await text(historyRows + ':last-child .command-use-count'), '×2');
    assert.equal(await text(historyRows + ':last-child .command-history-source'), '串口');
    assert.equal(await text(historyRows + ':last-child time'), capture.at);
    await click(historyRows + ':last-child');
    await until(() => evaluate(`document.querySelector('#archive-pages .archive-line[aria-current="true"]')?.textContent.includes(${JSON.stringify(first)}) &&
      document.querySelector('#d-in').disabled`), 'the grouped command opens the original captured line');
    const {key, serial, file, off} = await evaluate('commandListFixture.preview');
    assert.deepEqual({key, serial, file, off}, {key:'demo-k3', serial:'DEMO-002', file:capture.file, off:String(capture.off)});

    await openTool('#b-commands');
    const findChip = `Array.from(document.querySelectorAll('${chips}')).find(button => button.querySelector('code').textContent === ${JSON.stringify(first)})`;
    await until(() => evaluate(`!!${findChip}`), 'frequent commands from the same board in its read-only archive tab');
    const sendCount = await evaluate('commandListFixture.writes');
    assert.equal(await evaluate(`${findChip}.querySelector('.command-use-count').textContent`), '×2');
    await evaluate(`${findChip}.click()`);
    assert.equal(await evaluate(`document.querySelector('#d-in').value`), '');
    assert.match(await text('#d-status'), /当前会话只读/);
    await evaluate('commandListFixture.holdSameBoard = true');
    await click('#d-tabs [data-kind="serial"]');
    await until(() => evaluate(`!document.querySelector('#d-in').disabled && commandListFixture.pending.length > 0`), 'same board returns to writable serial while command refresh is pending');
    await evaluate(`${findChip}.click()`);
    assert.deepEqual(await evaluate(`(() => {
      const input = document.querySelector('#d-in');
      return [input.value, document.activeElement === input, commandListFixture.writes];
    })()`), [first, true, sendCount], 'the existing chip prefills the current same-board tab without sending');

    await evaluate(`commandListFixture.holdSameBoard = false;
      commandListFixture.pending.splice(0).forEach(resolve => resolve(Response.json({commands:[]})));`);
    await openTool('#b-command-nav');
    await until(() => page('1–30 / 32', true, false), 'return to the newest archived page');
    await evaluate('commandListFixture.holdHistory = true');
    await click('#command-history-next');
    await until(() => evaluate('commandListFixture.pending.length === 1'), 'delay the older page for the first board');
    await openBoard('demo-k1');
    await until(async () => await text(historyRows + ' .command-text') === 'echo other-board', 'input history follows the new selected board');
    assert.equal(await evaluate('commandListFixture.next.isConnected'), false, 'a replacement board owns new controls');
    await evaluate(`commandListFixture.pending.shift()(Response.json({total:32, commands:commandListFixture.captured}));`);
    await paint();
    assert.equal(await text(historyRows + ' .command-text'), 'echo other-board');
    assert.equal(await evaluate(`document.querySelector('#d-key').textContent`), 'SN DEMO-001');
    assert.deepEqual(await evaluate(`commandListFixture.requests.filter(query => query.offset === '30')[0]`),
      {key:'demo-k3', serial:'DEMO-002', view:'history', offset:'30', limit:'30'});
  } catch (error) {
    console.error(await evaluate(`(() => ({
      device:document.querySelector('#d-key').textContent,
      disabled:document.querySelector('#d-in').disabled,
      status:document.querySelector('#d-status').textContent,
      lines:commandListFixture.term ? ${bootedTerminal}.filter(Boolean).slice(-8) : [],
    }))()`));
    throw error;
  } finally {
    await evaluate(`(() => {
      const fixture = commandListFixture;
      window.fetch = fixture.fetch;
      for (const resolve of fixture.pending) resolve(Response.json({total:0,commands:[]}));
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof commandListFixture === 'undefined' && document.querySelectorAll('#grid > .dev').length === 3`),
      'restore the demo workbench');
  }
  console.log('ok - live input navigation, archived command metadata and line jump, board-scoped frequent commands and late page rejection');
};
