import type {Board} from '../device-directory/model';
import {requestWiring} from './client';
import {freeSlots, type Inventory} from './model';

const {h, render} = window.preact;

function WiringEntry({free, connected, open}: {free: number; connected: boolean; open: () => void}) {
  const note = free ? h('p', null,
    h('strong', null, String(free), ' 个控制槽位空闲'),
    h('span', null, '可以再接板卡。只看日志时接日志串口即可，不占槽位。')) :
    connected ? null : h('p', null,
      h('strong', null, '还没有接入板卡'),
      h('span', null, '先接日志串口，就能看日志和登录终端。'));
  return h('div', {className:'wiring-entry', 'data-attention':note ? '' : undefined},
    note,
    h('button', {id:'b-wiring-guide', type:'button', className:note ? 'pri' : '', 'aria-haspopup':'dialog', onClick:open},
      '接线指引'));
}

/* The device list's way into the wiring guide. It stays available to the
   station owner, and stands out while a slot is free or no board is attached. */
export function mountWiringEntry(browser: Window, host: HTMLElement | null, open: () => void) {
  let authorized = false, connected = true, attachments = '';
  let inventory: Inventory | null = null, request = 0;

  function draw() {
    if (!host) return;
    render(authorized ? h(WiringEntry, {free:inventory ? freeSlots(inventory) : 0, connected, open}) : null, host);
  }

  async function reload() {
    if (!host || !authorized) return;
    const current = ++request;
    try {
      const next = await requestWiring<Inventory>(browser.DeckLabUI.fetch.bind(browser.DeckLabUI), {action:'list'});
      if (current !== request) return;
      inventory = next;
      draw();
    } catch (_) {
      // Keep the last known count. The next attachment change reads it again.
    }
  }

  return {
    reload: () => { void reload(); },
    authorize(value: boolean) {
      if (value === authorized) return;
      authorized = value;
      if (!value) {
        request++;
        inventory = null;
      }
      draw();
      void reload();
    },
    devices(boards: Board[]) {
      connected = boards.some(board => board.alive && !board.controller);
      const next = boards.filter(board => board.alive).map(board => board.key + ' ' + (board.connection_id ?? '')).sort().join('\n');
      const changed = next !== attachments;
      attachments = next;
      draw();
      if (changed) void reload();
    },
  };
}
