import type {Board, SerialWarning} from '../device-directory/model';
import {requestWiring} from './client';
import {freeSlots, type Inventory} from './model';
import type {RackSnapshot, WatchRack} from './station-status';
import {firstPorts, type FirstBoards, type FirstSnapshot} from './first-board';

const {h, render} = window.preact;

function WiringEntry({inventory, connected, open, start}: {
  inventory: Inventory | null; connected: boolean; open: (inspect?:boolean) => void;
  start?:() => void;
}) {
  const bound = !!inventory?.serial_bindings?.length;
  const pending = inventory?.serial_bindings?.filter(row => row.controller_current === false &&
    inventory.serial_controllers?.some(c => c.key === row.controller_key)).length;
  const free = inventory ? freeSlots(inventory) : 0;
  const note = pending ? h('p', null, h('strong', null, String(pending), ' 处控制接线待核对')) :
    free ? h('p', null, h('strong', null, String(free), ' 个控制槽位空闲')) :
    connected ? null : h('p', null, h('strong', null, '还没有接入板卡'));
  return h('div', {className:'wiring-entry', 'data-attention':note ? '' : undefined},
    note,
    start && !bound && h('button', {id:'b-first-board', type:'button', className:note ? 'pri' : '',
      'aria-haspopup':'dialog', onClick:start}, '快速开始'),
    bound && h('button', {id:'b-rack-status', type:'button', 'aria-haspopup':'dialog', onClick:() => open(true)}, '3D 工位状态'),
    h('button', {id:'b-wiring-guide', type:'button', className:note && (bound || !start) ? 'pri' : '', 'aria-haspopup':'dialog',
      onClick:() => open()}, '接线指引'));
}

/* Reuse the owner-only list and the device directory's accepted polling cycle.
   A status view may observe them, but cannot replace a binding form's draft. */
export function mountWiringEntry(browser: Window, host: HTMLElement | null, open: (inspect?:boolean) => void, start?:() => void) {
  let authorized = false, topology = false, connected = true, attachments = '';
  let flashing: boolean | null = true;
  let inventory: Inventory | null = null, request = 0;
  let observer: ((value:RackSnapshot) => void) | undefined;
  let directory: {boards:Board[]; warnings:SerialWarning[]} | undefined;
  let received = 0, failure: 'stale'|'degraded'|'loading' = 'loading';
  let serverTime: number | undefined;
  let pending: AbortController | undefined, expiry = 0;
  const lifetime = 9000;
  let firstObserver:((snapshot:FirstSnapshot) => void) | undefined, firstExpiry = 0;

  // Observing a serial port needs only the device directory. A slow controller
  // query must not delay it or extend the lifetime of a disconnected port.
  function notifyFirst() {
    browser.clearTimeout(firstExpiry);
    if (!firstObserver) return;
    if (!authorized) return firstObserver({state:'denied'});
    const age = directory ? Date.now() - received : 0;
    if (age < 0 || age >= lifetime) return firstObserver({state:'stale'});
    if (directory || failure === 'loading') {
      firstExpiry = browser.setTimeout(() => firstObserver?.({state:'stale'}), lifetime-age);
    }
    firstObserver(directory ? {state:'ready', ports:firstPorts(directory.boards), warnings:directory.warnings,
      flashing, topology} : {state:failure});
  }

  const watchFirst:FirstBoards['watch'] = notify => {
    // Compare consecutive live directories while this guide is open.
    // Identity changes and retries can give an existing port a new key or
    // connection ID. Only a newly visible device path counts as an arrival.
    let last:Map<string, boolean> | undefined;
    let lastSeen = 0;
    const observe = (snapshot:FirstSnapshot) => {
      if (snapshot.state !== 'ready') {
        last = undefined;
        notify(snapshot);
        return;
      }
      const continuous = last && received >= lastSeen && received-lastSeen < lifetime;
      const next = new Map<string, boolean>();
      for (const port of snapshot.ports) {
        const added = !!continuous && (last?.get(port.device) ?? true);
        next.set(port.device, added);
        if (added) port.added = true;
      }
      last = next;
      lastSeen = received;
      notify(snapshot);
    };
    firstObserver = observe;
    notifyFirst();
    return () => {
      if (firstObserver !== observe) return;
      firstObserver = undefined;
      browser.clearTimeout(firstExpiry);
    };
  };
  const current:FirstBoards['current'] = port => {
    const age = Date.now() - received;
    if (!authorized || !directory || age < 0 || age >= lifetime || !port.connection) return false;
    const matches = firstPorts(directory.boards).filter(row => row.key === port.key);
    const row = matches[0];
    return matches.length === 1 && row.connection === port.connection && row.device === port.device &&
      row.serial === port.serial && row.managed === port.managed && !row.warning && !row.paused;
  };

  function draw() {
    if (!host) return;
    render(authorized ? h(WiringEntry, {inventory, connected, open, start}) : null, host);
  }

  function invalidate() {
    request++;
    pending?.abort();
    pending = undefined;
    browser.clearTimeout(expiry);
  }

  function unavailable(reason: 'stale'|'degraded' = 'stale') {
    failure = reason;
    directory = undefined;
    notifyFirst();
    if (!observer) return;
    invalidate();
    observer({state:authorized ? reason : 'denied'});
  }

  async function reload() {
    if (!host || !authorized) return;
    const current = ++request;
    pending?.abort();
    const operation = pending = new AbortController();
    const checked = received;
    try {
      const next = await requestWiring<Inventory>(browser.DeckLabUI.fetch.bind(browser.DeckLabUI),
        {action:'list'}, operation.signal);
      if (current !== request) return;
      inventory = next;
      draw();
      if (!observer || !directory) return;
      if (!checked || Date.now()-checked >= lifetime) return unavailable();
      if (!Array.isArray(next.serial_bindings) || !Array.isArray(next.serial_controllers)) {
        observer({state:'unsupported'});
        return;
      }
      observer({state:'ready', inventory:next, devices:directory.boards, checked, serverTime});
      browser.clearTimeout(expiry);
      expiry = browser.setTimeout(() => unavailable(), lifetime-(Date.now()-checked));
    } catch (error) {
      if (current === request && observer) {
        const status = (error as {status?:number})?.status;
        observer({state:status === 401 || status === 403 ? 'denied' : 'stale'});
      }
    } finally {
      if (current === request) pending = undefined;
    }
  }

  const watch: WatchRack = update => {
    observer = update;
    if (!authorized || !host) update({state:'denied'});
    else if (!directory || Date.now()-received >= lifetime) {
      update({state:directory ? 'stale' : failure});
      if (!directory && failure === 'loading') expiry = browser.setTimeout(() => unavailable(), lifetime);
    }
    else startReading();
    return () => {
      if (observer !== update) return;
      observer = undefined;
      invalidate();
    };
  };

  function startReading() {
    observer?.({state:'loading'});
    browser.clearTimeout(expiry);
    expiry = browser.setTimeout(() => unavailable(), lifetime);
    void reload();
  }

  return {
    watch, unavailable, watchFirst, current,
    reload: () => { void reload(); },
    authorize(value: boolean, canFlash: boolean | null = true, canViewTopology = false) {
      if (value === authorized && canFlash === flashing && canViewTopology === topology) return;
      flashing = canFlash;
      topology = canViewTopology;
      authorized = value;
      if (!value) {
        invalidate();
        inventory = null;
        directory = undefined;
        observer?.({state:'denied'});
      }
      notifyFirst();
      draw();
      void reload();
    },
    devices(boards: Board[], degraded = false, observedAt?: number, warnings: SerialWarning[] = []) {
      connected = boards.some(board => board.alive && !board.controller);
      const next = JSON.stringify(boards.filter(board => board.alive)
        .map(board => [board.key, board.connection_id, board.serial, board.management_mode, board.dev,
          !!board.controller, board.controller?.controller_identity]).sort());
      const changed = next !== attachments;
      attachments = next;
      draw();
      if (degraded || boards.some(b => b.registry_degraded)) return unavailable('degraded');
      const resumed = !directory || Date.now()-received >= lifetime;
      directory = {boards, warnings};
      serverTime = observedAt;
      received = Date.now();
      notifyFirst();
      if (observer && authorized && (changed || resumed)) startReading();
      else if (changed || observer && !pending) void reload();
    },
  };
}
