import type {Board} from '../device-directory/model';
import {requestWiring} from './client';
import {freeSlots, type Inventory} from './model';
import type {RackSnapshot, WatchRack} from './station-status';

const {h, render} = window.preact;

function WiringEntry({free, connected, bound, open}: {
  free: number; connected: boolean; bound: boolean; open: (inspect?:boolean) => void;
}) {
  const note = free ? h('p', null, h('strong', null, String(free), ' 个控制槽位空闲')) :
    connected ? null : h('p', null, h('strong', null, '还没有接入板卡'));
  return h('div', {className:'wiring-entry', 'data-attention':note ? '' : undefined},
    note,
    bound && h('button', {id:'b-rack-status', type:'button', 'aria-haspopup':'dialog', onClick:() => open(true)}, '3D 工位状态'),
    h('button', {id:'b-wiring-guide', type:'button', className:note ? 'pri' : '', 'aria-haspopup':'dialog',
      onClick:() => open()}, '接线指引'));
}

/* Reuse the owner-only list and the device directory's accepted polling cycle.
   A status view may observe them, but cannot replace a binding form's draft. */
export function mountWiringEntry(browser: Window, host: HTMLElement | null, open: (inspect?:boolean) => void) {
  let authorized = false, connected = true, attachments = '';
  let inventory: Inventory | null = null, request = 0;
  let observer: ((value:RackSnapshot) => void) | undefined;
  let directory: Board[] | undefined, received = 0, failure: 'stale'|'degraded'|'loading' = 'loading';
  let serverTime: number | undefined;
  let pending: AbortController | undefined, expiry = 0;
  const lifetime = 9000;

  function draw() {
    if (!host) return;
    render(authorized ? h(WiringEntry, {free:inventory ? freeSlots(inventory) : 0, connected,
      bound:!!inventory?.serial_bindings?.length, open}) : null, host);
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
      observer({state:'ready', inventory:next, devices:directory, checked, serverTime});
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
    watch, unavailable,
    reload: () => { void reload(); },
    authorize(value: boolean) {
      if (value === authorized) return;
      authorized = value;
      if (!value) {
        invalidate();
        inventory = null;
        directory = undefined;
        observer?.({state:'denied'});
      }
      draw();
      void reload();
    },
    devices(boards: Board[], degraded = false, observedAt?: number) {
      connected = boards.some(board => board.alive && !board.controller);
      const next = JSON.stringify(boards.filter(board => board.alive)
        .map(board => [board.key, board.connection_id, board.serial, board.management_mode, board.dev,
          !!board.controller, board.controller?.controller_identity]).sort());
      const changed = next !== attachments;
      attachments = next;
      draw();
      if (degraded || boards.some(b => b.registry_degraded)) return unavailable('degraded');
      const resumed = !directory || Date.now()-received >= lifetime;
      directory = boards;
      serverTime = observedAt;
      received = Date.now();
      if (observer && authorized && (changed || resumed)) startReading();
      else if (changed || observer && !pending) void reload();
    },
  };
}
