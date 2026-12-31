'use strict';

const assert = require('node:assert/strict');
const {execFileSync, spawn} = require('node:child_process');
const {createHash} = require('node:crypto');
const path = require('node:path');
const {createInterface} = require('node:readline');

async function checkTerminalObserver({origin, token, revokeCredential, api, mcp, rpc, evaluate, click, wait, until}) {
  const fill = (selector, value) => evaluate(`(() => {
    const field = document.querySelector(${JSON.stringify(selector)});
    field.value = ${JSON.stringify(value)};
    field.dispatchEvent(new Event('input', {bubbles:true}));
  })()`);
  const signIn = async key => { await fill('[name=token]', key); await click('#auth-form button'); };
  await rpc('Page.navigate', {url:origin + '/resources'});
  await wait('!!document.querySelector("#auth-form button") && document.readyState === "complete"', 'open the center');
  await signIn('invalid-project-key');
  await wait('document.querySelector("#status").textContent.includes("无法连接项目")', 'report an invalid project credential');
  await signIn(token);
  await wait('document.querySelector("#resources").textContent.includes("DEMO-002")', 'load the authorized project');
  const directory = await api('/nodes');
  assert.equal(directory.nodes.length, 1);
  assert.match(directory.nodes[0].version, /^\d+\.\d+\.\d+$/);
  assert.deepEqual(await mcp('list_nodes', {}), directory);
  await wait('document.querySelector("#nodes").textContent.includes(' + JSON.stringify('v' + directory.nodes[0].version) + ')',
    'display the version advertised by the station');
  assert.ok(await evaluate('!document.querySelector("[name=token]")?.value && !localStorage.length && !sessionStorage.length'));
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:844, deviceScaleFactor:1, mobile:true});
  assert.ok(await evaluate('document.documentElement.scrollWidth <= innerWidth && document.querySelector("#request-form").checkVisibility()'),
    'fit the allocation form to a phone viewport');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440, height:960, deviceScaleFactor:1, mobile:false});
  await fill('#request-form [name=caps]', 'ssh');
  await evaluate('document.querySelector("#request-form [name=caps]").focus()');
  await evaluate(`(() => {
    const send = window.fetch;
    window.fleetRequests = [];
    window.fleetRefreshes = 0;
    window.fetch = async (url, options) => {
      if (url === '/api/fleet/resources') {
        const reply = await send(url, options);
        fleetRefreshes++;
        return reply;
      }
      if (url !== '/api/fleet/allocations' || options?.method !== 'POST') return send(url, options);
      fleetRequests.push(JSON.parse(options.body).request_id);
      const reply = await send(url, options);
      if (fleetRequests.length === 1 && reply.ok) throw new TypeError('Response unavailable after commit');
      return reply;
    };
  })()`);
  await evaluate('document.querySelector("#refresh").dispatchEvent(new MouseEvent("click",{bubbles:true}))');
  await wait('window.fleetRefreshes > 0', 'fetch the refreshed project inventory');
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.ok(await evaluate('document.activeElement === document.querySelector("#request-form [name=caps]")'),
    'retain draft focus on refresh');
  assert.equal(await evaluate('document.querySelector("#request-form [name=caps]").value'), 'ssh');
  await click('#request-form button[type=submit]');
  await wait('document.querySelector("#status").textContent.includes("操作未确认")', 'show a lost allocation response');
  await wait('!document.querySelector("#request-form button[type=submit]").disabled', 'enable another submission after response loss');
  await click('#request-form button[type=submit]');
  await wait('window.fleetRequests.length === 2 && document.querySelector("#requests button[aria-current]")', 'recover the original request');
  const requestKeys = await evaluate('window.fleetRequests');
  assert.equal(requestKeys[0], requestKeys[1]);
  const {allocations: [allocation, duplicate]} = await api('/allocations');
  assert.equal(duplicate, undefined, 'retry after response loss must reuse the original allocation');
  assert.equal(allocation.capabilities[0], 'ssh');
  const {allocations: mcpAllocations} = await mcp('list_allocations', {});
  assert.deepEqual(mcpAllocations.map(entry => entry.id), [allocation.id]);
  // The project client already owns the terminal when the observer opens its receipt.
  const base = '/allocations/' + allocation.id;
  const commands = base + '/commands';
  const completed = command => until(async () => {
    const row = (await api(commands + '/' + command.id)).command;
    if (['queued', 'sent'].includes(row.status)) return false;
    assert.equal(row.status, 'ok', JSON.stringify(row));
    return true;
  }, command.kind);
  await until(async () => (await api(base)).allocation.state === 'active', 'activate the observer fixture lease');
  const assigned = (await api(base)).allocation;
  assert.equal(assigned.serial, 'DEMO-002');
  await wait('document.querySelector("#allocated-station")?.textContent.includes("由中心转发")',
    'explain the path for a station without direct maintenance');
  assert.equal(await evaluate('document.querySelector("#allocated-station button")'), null);
  await evaluate(`(() => {
    const send = window.fetch;
    const open = window.open;
    window.restoreMaintenanceTest = () => { window.fetch = send; window.open = open; };
    window.open = () => ({location: {replace: url => { window.stationPage = url; }}});
    window.fetch = async (url, options) => {
      if (url === '/api/fleet/maintenance-tickets') {
        window.stationTicket = JSON.parse(options.body);
        return Response.json({station_origin: 'https://station.example.test:8443', ticket: 'fixture-ticket'});
      }
      const response = await send(url, options);
      if (url !== '/api/fleet/resources' || !response.ok) return response;
      const inventory = await response.json();
      for (const resource of inventory.resources) {
        resource.capabilities.push('board-maintainer', 'board-lease-maintainer');
        resource.maintenance = 'available';
      }
      return Response.json(inventory);
    };
  })()`);
  await click('#refresh');
  await wait('document.querySelector("#allocated-station button") !== null', 'offer direct maintenance on the assigned board');
  assert.ok(await evaluate('!document.querySelector("#resources button, #operation-form, #watch-terminal") && !!document.querySelector("#history")'));
  await click('#allocated-station button');
  await wait('Boolean(window.stationPage)', 'open the assigned station');
  assert.deepEqual(await evaluate('window.stationTicket'), {
    node_id:assigned.node_id, resource_id:assigned.resource_id, purpose:'web', allocation_id:allocation.id,
  });
  assert.equal(await evaluate('window.stationPage'),
    'https://station.example.test:8443/fleet-maintenance#ticket=fixture-ticket&purpose=web');
  await click('#allocated-station button:nth-of-type(2)');
  await wait('window.stationPage.endsWith("purpose=mcp")', 'open the workstation MCP grant');
  assert.deepEqual(await evaluate('window.stationTicket'), {
    node_id:assigned.node_id, resource_id:assigned.resource_id, purpose:'mcp', allocation_id:allocation.id,
  });
  await evaluate('window.restoreMaintenanceTest()');
  await click('#refresh');
  await wait('document.querySelector("#operation-form")?.checkVisibility()', 'keep the operation fallback for older workstations');
  await evaluate(`(() => {
    const send = window.fetch;
    window.eventReconnects = [];
    window.fetch = (url, options) => {
      if (typeof url === 'string' && url.startsWith('/api/fleet/events?after=')) {
        eventReconnects.push(new URL(url, location.href).searchParams.get('after'));
        if (eventReconnects.length === 1) return Promise.reject(new TypeError('Event connection disconnected'));
      }
      return send(url, options);
    };
  })()`);
  const {command: open} = await mcp('open_terminal', {allocation_id:allocation.id,
    request_id:'browser-terminal-open', channel:'ssh'});
  await completed(open);
  const original = await mcp('get_operation', {allocation_id:allocation.id, command_id:open.id});
  assert.deepEqual(original, await api(commands + '/' + open.id));
  const {session_id} = original.command.result;

  const receiptButton = `Array.from(document.querySelectorAll('#commands button')).find(b => b.textContent.includes(${JSON.stringify(open.id.slice(0, 8))}))`;
  await wait('!!' + receiptButton, 'find the existing terminal receipt');
  await wait('window.eventReconnects.length >= 2', 'reopen the project subscription after a network interruption');
  const [lostCursor, resumedCursor] = await evaluate('window.eventReconnects');
  assert.match(lostCursor, /^\d+$/);
  assert.equal(resumedCursor, lostCursor);
  await evaluate(receiptButton + '.click()');
  await wait('document.querySelector("#watch-terminal")?.hidden === false', 'offer continuous observation');
  await click('#watch-terminal');
  await wait('document.querySelector("#watch-output").textContent.includes("root@demo-k3:~#")', 'see the existing SSH prompt without entering a command');
  const history = async () => (await api(commands)).commands;
  await until(async () => (await history()).filter(row => row.kind === 'terminal-read' && row.status === 'ok').length >= 2,
    'keep reading after the first output');
  await click('#watch-terminal');
  assert.equal(await evaluate('document.querySelector("#watch-terminal").getAttribute("aria-pressed")'), 'false');
  const rows = await history();
  assert.deepEqual(rows.filter(row => row.kind !== 'terminal-read').map(row => row.kind), ['terminal-open', 'claim']);
  assert.deepEqual((await api('/allocations')).allocations.map(a => a.id), [allocation.id]);
  for (const row of rows.filter(row => row.kind === 'terminal-read' && row.status === 'ok')) {
    assert.equal((await api(commands + '/' + row.id)).command.result.session_id, session_id);
  }

  await evaluate(`(() => {
    const select = document.querySelector('#operation-form [name=operation]');
    select.value = 'terminal-close';
    select.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  await fill('#operation-form [name=sessionId]', session_id);
  await click('#operation-form button[type=submit]');
  let closed;
  await until(async () => Boolean(closed = (await history()).find(row => row.kind === 'terminal-close')),
    'submit a close on the existing terminal through the dashboard');
  await completed(closed);
  await click('#release');
  await until(async () => (await api(base)).allocation.state === 'released', 'release the lease from the dashboard');
  assert.equal((await api(base)).allocation.state, 'released');
  assert.deepEqual(await mcp('get_allocation', {allocation_id:allocation.id}), await api(base));
  await evaluate(`(() => {
    const send = window.fetch;
    window.fetch = (url, options) => {
      if (url !== '/api/fleet/resources') return send(url, options);
      window.fetch = send;
      return new Promise(resolve => { window.finishObsoleteFleetRead = () => resolve(Response.json({resources:[{
        id:'obsolete', serial:'obsolete-project-serial', model:'Obsolete board',
        node_id:'old', node_name:'Old node', capabilities:['ssh'], online:true, available:true
      }]})); });
    };
  })()`);
  await click('#refresh');
  await wait('typeof window.finishObsoleteFleetRead === "function"', 'hold an in-flight refresh');
  await click('#logout');
  await wait('document.querySelector("#auth-form") && !document.querySelector("#watch-output")?.checkVisibility()', 'clear terminal output on logout');
  await signIn(token);
  await wait('document.querySelector("#resources").textContent.includes("DEMO-002")', 'start a new project session');
  await evaluate('window.finishObsoleteFleetRead()');
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.doesNotMatch(await evaluate('document.querySelector("#resources").textContent'), /obsolete-project-serial/);
  revokeCredential();
  await click('#refresh');
  await wait('document.querySelector("#status").textContent.includes("会话已失效")', 'react to real project credential revocation');
  assert.ok(await evaluate('!document.querySelector("#dashboard").checkVisibility() && !document.querySelector("#auth-form [name=token]").value'));
  assert.doesNotMatch(await evaluate('document.querySelector("#resources").textContent'), /DEMO-002/);
  console.log('ok - center preserves request drafts, retries the same allocation and discards responses from a signed-out session');
  console.log('ok - center Web and Streamable HTTP MCP share a lease, terminal observation, and original receipts');
}

// Register through the workstation Web UI and verify which boards the real center receives.
module.exports = async function checkFleetStation({address, fixture, evaluate, rpc, until}) {
  const cwd = path.resolve(__dirname, '..');
  const {binary, database, port, invite, token, browser} = fixture;
  assert.equal(address, fixture.address);
  const origin = 'http://127.0.0.1:' + port;
  async function run() {
    const pane = '#settings-panel-fleet';
    const wait = (condition, label) => until(() => evaluate(condition), label);
    const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
    const api = async (route, body) => {
      const response = await fetch(origin + '/api/fleet' + route, {method:body ? 'POST' : 'GET',
        headers:{Authorization:'Bearer ' + token, 'Content-Type':'application/json'}, body:JSON.stringify(body)});
      assert.equal(response.status, 200);
      return response.json();
    };
    const mcp = async (name, args) => {
      const response = await fetch(origin + '/mcp', {method:'POST', headers:{Authorization:'Bearer ' + token,
        Accept:'application/json, text/event-stream', 'Content-Type':'application/json', 'MCP-Protocol-Version':'2025-06-18'},
      body:JSON.stringify({jsonrpc:'2.0', id:1, method:'tools/call', params:{name, arguments:args}})});
      assert.equal(response.status, 200);
      const reply = await response.json();
      assert.ok(reply.result?.structuredContent && !reply.result.isError, name + ' did not return a successful receipt');
      return reply.result.structuredContent;
    };
    const resources = async () => (await api('/resources')).resources;
    const state = async () => (await fetch(address + 'api/fleet-node')).json();
    const configureStation = async settings => {
      const {revision} = await state();
      const response = await fetch(address + 'api/fleet-node', {method:'POST', headers:{
        Origin:new URL(address).origin, 'Content-Type':'application/json',
      }, body:JSON.stringify({action:'configure', revision, shared_serials:['DEMO-002'], ...settings})});
      assert.equal(response.status, 200);
      return response.json();
    };
    const apply = () => click(pane + ' button[type=submit]');
    const feedback = async text => {
      const read = () => evaluate('document.querySelector("#settings-panel-fleet [role=status]").textContent');
      try { await until(async () => await read() === text, text); }
      catch (error) { throw new Error(error.message + ' (status: ' + await read() + ')'); }
    };
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open real workstation settings');
    await click('#settings-tab-flash');
    await evaluate(`Array.from(document.querySelectorAll('#settings-panel-flash button'))
      .find(button => button.textContent === '初始化向导').click()`);
    await wait('document.querySelector(".wiring-guide-nav")?.textContent.includes("工位访问")', 'open workstation setup');
    await wait('!!document.querySelector("[data-guide-step=overview]:enabled")', 'finish loading the guide');
    assert.equal(await evaluate('!!document.querySelector(".station-scene")'), false);
    await click('[data-guide-step=overview]');
    await wait('!!document.querySelector(".station-scene[aria-busy=false] canvas, .station-fallback img")',
      'show the assembled workstation without requiring a diagram toggle');
    assert.equal(await evaluate(`!!document.querySelector('.station-overview a[href$="u4f-ports.jpg"]')`), true);
    assert.equal(await evaluate('!!document.querySelector("#wiring-diagram-slot, #wiring-guide-uart, #station-usb-length")'), false);
    if (await evaluate('!!document.querySelector(".station-scene canvas")')) {
      await click('.station-angles [data-angle="4"]');
      await click('.station-cables [data-kind="control"]');
      await wait('document.querySelector(".station-port-note")?.textContent.includes("FDL")', 'show the Pico switch pads');
      await click('.station-layers [data-layer="2"]');
      await wait('document.querySelector(".station-port-note")?.textContent.includes("J14")', 'switch to the CoM260 header');
      await click('.station-angles [data-angle="6"]');
      await wait('document.querySelector(".station-travel input")?.max === "116"', 'show the tray travel control');
    }
    await click('#wiring-station-toggle');
    await wait('document.querySelector(".station-dc")?.textContent.includes("四个 USB 口对面是 DC IN，侧边是 DC OUT")',
      'show the physical PCB1 power jacks without WebGL');
    assert.equal(await evaluate('document.querySelector(".station-dc").textContent.includes("39 cm → DC OUT → CoM260 DC IN 60 cm")'),
      true);
    await click('#wiring-station-toggle');
    const selectBay = (layer, board) => evaluate(`(() => {
      const select = document.querySelector('[data-bay="${layer}"]');
      select.value = ${JSON.stringify(board)};
      select.dispatchEvent(new Event('change', {bubbles:true}));
    })()`);
    await click('#station-k1');
    await wait('document.querySelector(".station-layer-strip").textContent.includes("K1 MUSE Pi Pro")',
      'select the layout with a K1 in bay 4');
    if (await evaluate('!!document.querySelector(".station-scene canvas")')) {
      await click('.station-angles [data-angle="0"]');
      await wait('document.querySelector(".station-port-note")?.textContent.includes("尺寸未经实测")',
        'identify the K1 standoff lengths as estimates');
    }
    const downloads = () => evaluate('Array.from(document.querySelectorAll(".wiring-assembly a[download]"), a => a.download).sort()');
    await click('[data-guide-step=rack]');
    await wait('document.querySelector(".wiring-assembly .station-trays")?.textContent.includes("4 只相同的一体托盘")',
      'show the same universal trays for the K1 layout');
    const mixedDownloads = await downloads();
    assert.deepEqual(mixedDownloads, ['DeckLab-U4F-Lite.3mf', 'DeckLab-U4F.3mf', 'DeckLab-U4F-Tray.3mf',
      'DeckLab-U4F-Lite-Left.3mf', 'DeckLab-U4F-Left.3mf'].sort());
    await click('[data-guide-step=overview]');
    await wait('!!document.querySelector("#station-reset")', 'return to the layout picker');
    await click('#station-reset');
    await selectBay(2,'Pico');
    await selectBay(3,'empty');
    await selectBay(4,'CoM260');
    await wait('document.querySelector(".station-layer-strip").textContent.includes("CoM260 · Board0 · OTG 07 · UART 08 · LAN 4")',
      'move the switched board without renumbering hub ports');
    await click('#wiring-station-toggle');
    await wait('document.querySelectorAll(".station-lengths tbody tr").length === 3 && !Array.from(document.querySelectorAll("[data-lan]")).some(e => e.dataset.lan === "3")',
      'omit the empty bay from cable estimates');
    assert.ok(await evaluate('decodeURIComponent(document.querySelector("#station-csv").href).includes("4,CoM260,供电,PCB1 DC OUT")'));
    // This demo disables station-owner recovery. The guide must not turn a
    // simulated layout into live board observations or load offline examples.
    await click('#station-monitor');
    await wait('!!document.querySelector(".station-monitor[data-source=denied]")', 'hide owner-only rack readings');
    assert.equal(await evaluate('!!document.querySelector("#station-scenario, #station-next-issue")'), false);
    await click('#station-design');
    await wait('Array.from(document.querySelectorAll("[data-bay]"))[0]?.value === "CoM260"', 'preserve the design on return');
    await click('[data-guide-step=rack]');
    await wait('!!document.querySelector(".wiring-assembly a[download]")', 'show the optional complete print kit');
    await wait('document.querySelector(".wiring-step-graphic img")?.naturalWidth === 2220 && document.querySelector(".wiring-step-graphic img").naturalHeight === 3140',
      'load the ten-step assembly sheet');
    for (const [step, model] of [[6, 'K1 MUSE Pi Pro'], [7, 'Pico'], [8, 'CoM260']]) {
      await click(`[data-assembly="${step}"]`);
      await wait(`document.querySelector(".wiring-assembly h3")?.textContent.includes("${model}")`,
        `show the illustrated ${model} placement step`);
      if (step === 6) {
        assert.match(await evaluate('document.querySelector(".wiring-assembly").textContent'),
          /平底或内螺纹.*裸板.*突出螺杆.*不适用.*保留原装上下铜柱.*下方四根短铜柱.*四个托位.*未装散热器.*尺寸未经实测/);
      }
    }
    await click('[data-assembly="10"]');
    await wait('document.querySelector(".wiring-assembly h3")?.textContent.includes("单独取出一层")', 'show the last assembly step');
    assert.ok(await evaluate(`(() => {
      const frame = document.querySelector(".wiring-step-graphic").getBoundingClientRect();
      const image = document.querySelector(".wiring-step-graphic img").getBoundingClientRect();
      const scale = image.width / 2220;
      return Math.abs((frame.left - image.left) / scale - 1136) < 1 &&
        Math.abs((frame.top - image.top) / scale - 2493) < 1;
    })()`), 'keep the final illustration aligned with its cell');
    assert.deepEqual(await downloads(), mixedDownloads);
    assert.equal(await evaluate(`!!document.querySelector('.wiring-assembly a[href$="u4f-lite-assembly.jpg"]')`), true);
    assert.equal(await evaluate('!!document.querySelector(".station-scene canvas")'), false);
    await click('[data-guide-step=connect]');
    await wait('document.querySelector("#wiring-diagram-slot")?.options.length === 3', 'show the three wiring modes');
    const wiringChoice = () => evaluate(`['bay','board','slot'].map(id => document.querySelector('#wiring-diagram-' + id).value)`);
    assert.deepEqual(await wiringChoice(), ['1','pico','1-3']);
    assert.equal(await evaluate('document.querySelector("#wiring-diagram-board").checkVisibility()'), false);
    await click('.wiring-bay-sequence .station-tools button:last-child');
    assert.deepEqual(await wiringChoice(), ['2','pico','1-3']);
    await click('.wiring-bay-sequence .station-tools button:last-child');
    assert.deepEqual(await wiringChoice(), ['4','com260','0']);
    assert.equal(await evaluate('document.querySelector("[data-photo=place]").getAttribute("aria-pressed")'), 'true');
    await click('[data-photo=controller]');
    await wait('document.querySelectorAll("[data-controller-slot]").length === 1 && document.querySelector("[data-controller-slot]").dataset.controllerSlot === "0"',
      'highlight only the selected Board0 socket even before binding a controller');
    await click('.wiring-adjustments summary');
    assert.equal(await evaluate('document.querySelector("#wiring-diagram-board").checkVisibility()'), true);
    const chooseWiring = (field, value) => evaluate(`(() => {
      const select = document.querySelector("#wiring-diagram-${field}");
      select.value = "${value}";
      select.dispatchEvent(new Event("change", {bubbles:true}));
    })()`);
    // Read the rendered tips in the original image, so the box model and
    // responsive cropping are exercised alongside the position labels.
    const checkHeader = async (signals, y, outside) => {
      await wait('document.querySelector(".wiring-board-photo[data-header=true] img")?.naturalWidth > 0',
        'load the header detail');
      const tips = await evaluate(`(() => {
        const header = document.querySelector('.wiring-board-photo[data-header=true]');
        const image = header.querySelector('img');
        const rect = image.getBoundingClientRect();
        const scale = rect.width / image.naturalWidth;
        return Array.from(header.querySelectorAll('.wiring-photo-pin'), mark => {
          const box = mark.getBoundingClientRect();
          const line = parseFloat(getComputedStyle(mark, '::after').height) - parseFloat(getComputedStyle(mark).borderTopWidth);
          const tip = ${outside} ? box.top - line : box.bottom + line;
          return [Number(mark.textContent), (box.left + box.width/2 - rect.left)/scale, (tip - rect.top)/scale];
        });
      })()`);
      assert.deepEqual(tips.map(([n]) => n).sort((a,b) => a - b), Object.keys(signals).map(Number));
      for (const [n, x, tip] of tips) {
        assert.ok(Math.abs(x - signals[n]) < 1.5 && Math.abs(tip - y) < 2, `header position ${n} at ${x}, ${tip}`);
      }
    };
    await click('[data-photo=control]');
    await checkHeader({1:500, 2:513, 3:525, 4:538}, 207, false);
    assert.ok(await evaluate('document.querySelector(".wiring-control-cable")?.checkVisibility()'));
    assert.deepEqual(await evaluate(`(() => {
      const header = document.querySelector('.wiring-j14-pins');
      const center = el => {
        const box = el.getBoundingClientRect();
        return box.left + box.width / 2;
      };
      const plugs = [...document.querySelectorAll('.wiring-control-cable [data-contact]')];
      return [header.querySelectorAll('[data-pin]').length, ...plugs.map(group => {
        const pin = header.querySelector('[data-pin="' + group.textContent + '"]');
        return Math.abs(center(pin) - center(group.querySelector('circle'))) < 1;
      })];
    })()`), [12, true, true, true, true]);
    await chooseWiring('bay', '0');
    await chooseWiring('board', 'muse-pi-pro');
    await click('[data-photo=uart]');
    await checkHeader({3:786, 4:767, 5:748}, 577.5, true);
    assert.deepEqual(await evaluate(`(() => {
      const pins = [...document.querySelectorAll('.wiring-console-photo .wiring-photo-pin')];
      const sockets = [...document.querySelectorAll('.wiring-wire-key')];
      const colors = pins.map(pin => getComputedStyle(pin).backgroundColor);
      return [colors.length, new Set(colors).size, pins.every((pin, i) =>
        colors[i] === getComputedStyle(pin, '::after').backgroundColor &&
        colors[i] === getComputedStyle(sockets[i], '::before').backgroundColor &&
        colors[i] !== getComputedStyle(pin).color)];
    })()`), [3, 3, true]);
    assert.equal(await evaluate('document.querySelectorAll(".wiring-skip-pin").length'), 2);
    assert.equal(await evaluate('!!document.querySelector(".wiring-control-cable")'), false);
    await chooseWiring('bay', '1');
    await wait('document.querySelector("#wiring-diagram-board").value === "pico"', 'use the planned first bay for Pico photos');
    // Returning from manual mode creates a new, collapsed bay selector.
    await click('.wiring-adjustments summary');
    assert.equal(await evaluate('document.querySelector("#wiring-diagram-slot").checkVisibility()'), true);
    // A station without a configured controller can default to serial only.
    // The reset diagram must also be selectable before a controller is bound.
    assert.deepEqual(await evaluate(`(() => {
      const select = document.querySelector('#wiring-diagram-slot');
      select.value = '1-3';
      select.dispatchEvent(new Event('change',{bubbles:true}));
      return Array.from(select.options, option => option.value);
    })()`), ['serial', '0', '1-3']);
    await click('[data-photo=control]');
    await wait('document.querySelector("#wiring-diagram-slot").value === "1-3" && !!document.querySelector(".wiring-polarity")',
      'show the actual reset pins before choosing a serial connection');
    // Only the cable sockets identify colors. All PCB callouts and male
    // lead tags have the same finish even when their socket colors differ.
    assert.deepEqual(await evaluate(`(() => {
      const sameFinish = (selector, property) => {
        const items = [...document.querySelectorAll(selector)];
        return items.length === 4 && new Set(items.map(el => getComputedStyle(el)[property])).size === 1;
      };
      const sockets = [...document.querySelectorAll('.wiring-wire-key')];
      return [sameFinish('.wiring-photo-pin', 'backgroundColor'),
        sameFinish('.wiring-control-cable [data-contact] circle', 'fill'),
        new Set(sockets.map(el => getComputedStyle(el, '::before').backgroundColor)).size,
        document.querySelectorAll('.wiring-unused-pad').length];
    })()`), [true, true, 4, 2]);
    assert.equal(await evaluate('!!document.querySelector("#wiring-guide-uart")'), false);
    await click('[data-guide-step=identify]');
    await wait('!!document.querySelector("#wiring-guide-uart") && !document.querySelector(".wiring-diagram")',
      'show the board serial selector for the reset wiring');
    await click('.wiring-dialog .agent-share-head button');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[type=password]") !== null', 'show station registration');
    await evaluate(`DeckLabI18n.setLocale("en");`);
    await wait('document.querySelector("#settings-tab-fleet").textContent === "Resource sharing"', 'English resource sharing tab');
    assert.equal(await evaluate('document.querySelector(".settings-footer").checkVisibility()'), false);
    await evaluate(`(() => {const fields=document.querySelectorAll("#settings-panel-fleet input");
      fields[0].value=${JSON.stringify(origin)}; fields[1].value="Sample 工位名称"; fields[2].value="bad";})()`);
    await apply();
    await feedback('Enter a valid scheduler registration code.');
    await evaluate(`(async () => {
      const before = confirm;
      let asked = 0;
      try {
        window.confirm = () => { asked++; return false; };
        document.querySelector('.settings-header button:last-child').click();
        await Promise.resolve();
        if (asked !== 1 || !document.querySelector('.settings-dialog').open ||
            document.querySelector('#settings-panel-fleet input[type=password]').value !== 'bad') {
          throw new Error('Registration draft lost while correcting the rejected code');
        }
      } finally { window.confirm = before; }
    })()`);
    await evaluate('document.querySelector("#settings-panel-fleet input[type=password]").value=' + JSON.stringify(invite));
    await apply();
    await feedback('Station registered');
    assert.equal(await evaluate('document.querySelector("#settings-panel-fleet strong").textContent'), 'Sample 工位名称');
    assert.equal((await state()).share_all, false);
    assert.deepEqual(await resources(), []);
    const board = pane + ' input[value=DEMO-002]';
    await click(board);
    await apply();
    await feedback('Sharing settings saved');
    await until(async () => {
      const list = await resources();
      return list.length === 1 && list[0].serial === 'DEMO-002' && list[0].available && !list[0].paused;
    }, 'selected board is available in the scheduler');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close saved settings before visiting the center');
    const revokeCredential = () => {
      const id = createHash('sha256').update(browser).digest('hex').slice(0, 24);
      execFileSync(binary, ['--db', database, 'revoke-token', 'demo', id], {
        cwd, timeout:12000, env:{HOME:path.dirname(database), SystemRoot:process.env.SystemRoot},
      });
    };
    await checkTerminalObserver({origin, token:browser, revokeCredential, api, mcp, rpc, evaluate, click, wait, until});
    await rpc('Page.navigate', {url:address});
    await wait('document.querySelectorAll(".dev").length === 3', 'return to the registered workstation');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open the saved sharing settings');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[value=DEMO-002]")?.checked', 'restore the shared board context');
    await click(pane + ' form > label:first-of-type input');
    await apply();
    await until(async () => {
      const list = await resources();
      return list.length === 1 && list[0].serial === 'DEMO-002' && list[0].paused && !list[0].available;
    }, 'pausing suspends new allocations for this board');
    await wait('document.querySelector("#settings-panel-fleet form")?.inert === false && document.querySelector("#settings-panel-fleet time")', 'show last successful sync');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close saved station settings');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'reopen station settings');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[value=DEMO-002]")?.checked', 'persist selected device');
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet form > label:first-of-type input").checked'));
    await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:844, deviceScaleFactor:1, mobile:true});
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet").scrollWidth <= document.querySelector("#settings-panel-fleet").clientWidth'));
    await click(pane + ' form > label:first-of-type input');
    await click(pane + ' form > label:nth-of-type(2) input');
    assert.ok(await evaluate('Array.from(document.querySelectorAll("#settings-panel-fleet fieldset input")).every(input => input.checked && input.disabled)'));
    await click(pane + ' form > label:nth-of-type(2) input');
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#settings-panel-fleet fieldset input:checked"), input => input.value)'), ['DEMO-002']);
    await click(pane + ' form > label:nth-of-type(2) input');
    await apply();
    await until(async () => {
      const list = await resources();
      return ['DEMO-001', 'DEMO-002'].every(sn => list.some(r => r.serial === sn && r.available && !r.paused));
    }, 'resume and include all online boards');
    const pause = `document.querySelector(${JSON.stringify(pane + ' form > label:first-of-type input')})`;
    const all = `document.querySelector(${JSON.stringify(pane + ' form > label:nth-of-type(2) input')})`;
    await wait('document.querySelector("#settings-panel-fleet form")?.inert === false', 'finish saving sharing settings');
    await configureStation({paused:true, share_all:true});
    await wait(`${pause}.checked`, 'observe a newer server revision while the form is clean');
    await click(pane + ' form > label:first-of-type input');
    const newer = await configureStation({paused:true, share_all:false});
    await wait('document.querySelector("#settings-panel-fleet [role=alert]")?.textContent.includes("Another client changed")',
      'warn about the newer revision while the owner is editing');
    assert.equal(await evaluate(`${pause}.checked`), false, 'preserve the unsaved pause choice');
    assert.equal(await evaluate(`${all}.checked`), true, 'preserve the draft baseline until refresh');
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet button[type=submit]").disabled'));
    await evaluate(`(() => {
      const before = confirm;
      try {
        window.confirm = () => true;
        document.querySelector('#settings-panel-fleet .settings-actions button:nth-child(2)').click();
      } finally { window.confirm = before; }
    })()`);
    await wait(`${pause}.checked && !${all}.checked && !document.querySelector("#settings-panel-fleet button[type=submit]").disabled`,
      'replace the draft only after the owner confirms refresh');
    assert.equal((await state()).revision, newer.revision, 'watching and refreshing do not save a new revision');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await wait('document.querySelector("#settings-tab-fleet").textContent === "资源共享"', 'Chinese tab');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close resource sharing');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open a fresh settings instance');
    await evaluate(`(() => {
      const before = fetch;
      window.fetch = (url, options) => {
        if (url !== '/api/fleet-node') return before(url, options);
        window.fetch = before;
        window.pendingStationRead = options.signal;
        return new Promise((resolve, reject) => options.signal.addEventListener('abort',
          () => reject(new DOMException('Dialog closed', 'AbortError')), {once: true}));
      };
    })()`);
    await click('#settings-tab-fleet');
    await wait('!!window.pendingStationRead', 'start pending station read');
    await click('.settings-header button:last-child');
    await wait('window.pendingStationRead.aborted', 'closing the settings component cancels its pending read');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'reopen settings to leave the center');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet .settings-actions button:last-child")?.textContent === "退出中心"',
      'show owner exit action');
    await evaluate(`(() => {
      const before = confirm;
      try {
        window.confirm = () => false;
        document.querySelector('#settings-panel-fleet .settings-actions button:last-child').click();
      } finally { window.confirm = before; }
    })()`);
    assert.equal((await state()).enrolled, true);
    await evaluate(`(() => {
      const before = confirm;
      try {
        window.confirm = () => true;
        document.querySelector('#settings-panel-fleet .settings-actions button:last-child').click();
      } finally { window.confirm = before; }
    })()`);
    await feedback('已退出中心');
    assert.equal((await state()).enrolled, false);
    assert.deepEqual(await resources(), []);
    await wait('document.querySelector("#settings-panel-fleet input[type=password]")?.value === ""', 'show a fresh enrollment form');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close unregistered station settings');

    // The fixture's real center runs on HTTP. Exercise HTTPS-only settings
    // with a saved policy and inspect the exact revision submitted by the UI.
    await evaluate(`(() => {
      const send = window.fetch;
      let station = {enrolled:true, name:'Role fixture', center_url:'https://center.example.test',
        paused:false, share_all:false, shared_serials:['DEMO-001', 'EXISTING-001'],
        maintenance_serials:['EXISTING-001'], revision:1, last_sync:0, error:''};
      window.fetch = (url, options) => {
        if (url !== '/api/fleet-node') return send(url, options);
        if (options?.method === 'POST') {
          window.sharingRoleSave = JSON.parse(options.body);
          station = {...station, ...window.sharingRoleSave, revision:station.revision + 1};
        }
        return Promise.resolve(Response.json(station));
      };
    })()`);
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open the HTTPS sharing policy fixture');
    await click('#settings-tab-fleet');
    const role = serial => `document.querySelector(${JSON.stringify(pane + ` input[value=${serial}]`)})
      ?.closest('.fleet-resource-row').querySelector('select')`;
    await wait(`${role('DEMO-001')}?.value === 'allocation'`, 'retain scheduling-only permission from the saved policy');
    assert.equal(await evaluate(`${role('EXISTING-001')}?.value`), 'maintainer');
    assert.equal(await evaluate(`document.querySelectorAll(${JSON.stringify(pane + ' fieldset')}).length`), 1);
    await click(board);
    await wait(`${role('DEMO-002')}?.value === 'maintainer'`, 'default the newly shared board to maintainer');
    await evaluate(`(() => {
      const select = ${role('EXISTING-001')};
      select.value = 'allocation';
      select.dispatchEvent(new Event('change', {bubbles:true}));
    })()`);
    await apply();
    await wait('window.sharingRoleSave?.revision === 1', 'save per-board permissions in the existing sharing policy');
    assert.deepEqual(await evaluate('window.sharingRoleSave.shared_serials'), ['DEMO-001', 'DEMO-002', 'EXISTING-001']);
    assert.deepEqual(await evaluate('window.sharingRoleSave.maintenance_serials'), ['DEMO-002']);
    await feedback('共享设置已保存');
    await wait(`${role('EXISTING-001')}?.value === 'allocation'`, 'restore the saved downgrade');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close the HTTPS sharing policy fixture');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440, height:960, deviceScaleFactor:1, mobile:false});
    console.log('ok - workstation Web registration, board selection, pause/resume, persisted settings, mobile viewport and translation');
    console.log('ok - workstation Web reflects new sharing revisions and preserves a conflicting draft until refresh');
    console.log('ok - workstation Web unenrollment clears sharing only after center confirmation');
    console.log('ok - workstation Web saves per-board roles in one list and defaults new shares to maintainer');
  }
  await Promise.race([run(), fixture.exited.then(() => { throw new Error('Fleet fixture exited during the browser check'); })]);
};

// The driver owns both test binaries, their temporary directories and the
// center database. Its first line contains disposable grants; never log it.
module.exports.start = async function start() {
  const child = spawn(process.env.PYTHON || 'python3', ['tools/test_fleet_station.py', '--browser-fixture'], {
    cwd:path.resolve(__dirname, '..'), windowsHide:true, stdio:['pipe', 'pipe', 'inherit'],
  });
  const exited = new Promise(resolve => child.once('close', resolve));
  child.stdin.on('error', () => {}); // Check the driver's exit status on close.
  let closing;
  const close = () => closing ||= (async () => {
    child.stdin.end();
    const status = await exited;
    if (status !== 0) throw new Error('Fleet browser fixture failed');
  })();
  try {
    const lines = createInterface({input:child.stdout});
    const ready = await new Promise((resolve, reject) => {
      child.once('error', reject);
      lines.once('line', line => {
        try { resolve(JSON.parse(line)); }
        catch { reject(new Error('Fleet fixture did not supply the paired endpoints')); }
      });
      lines.once('close', () => reject(new Error('Fleet fixture stopped before startup')));
    });
    assert.match(ready.address, /^http:\/\/127\.0\.0\.1:\d+\/$/);
    return {...ready, close, exited};
  } catch (error) {
    await close().catch(() => {});
    throw error;
  }
};
