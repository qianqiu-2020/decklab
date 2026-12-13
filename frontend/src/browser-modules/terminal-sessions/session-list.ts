import type {Session, View} from './model';
import {sessionIdentity} from './model';

const {byId: $, fetch, showTerminalStatus} = window.DeckLabUI;

interface SessionListOptions {
  current(): View | null;
  isCurrent(view: View | null): view is View;
  selected(): string | null;
  connection(key: string): string | undefined;
  createView(key: string, sid: string): View;
  renderTabs(): void;
  resize(): void;
  refreshRecords(): void;
  startArchive(view: View, session: Session): void;
  startLive(view: View): void;
}
interface SessionListReply {key?: string; sessions?: Session[]}

export function createSessionList(options: SessionListOptions) {
  let sessions: Session[] = [];
  let receipt: {view: View; identity: string; sequence: number; resolve(sequence?: number): void} | undefined;
  function finishReceipt(sequence?: number) {
    receipt?.resolve(sequence);
    receipt = undefined;
  }
  function reset() {
    finishReceipt();
    sessions = [{sid:'serial', kind:'serial'}];
  }
  reset();

  function find(sid: string) { return sessions.find(session => session.sid === sid); }
  function focus() { $('d-term').scrollIntoView?.({behavior:'smooth', block:'start'}); }

  function open(sid: string, reopen = false) {
    const key = options.selected();
    if (!key) return;
    if (!reopen && sid === options.current()?.sid) { focus(); return; }
    const session = find(sid);
    const view = options.createView(key, sid);
    showTerminalStatus('');
    options.resize();
    options.renderTabs();
    void refresh();
    options.refreshRecords();
    if (session?.kind === 'log') options.startArchive(view, session);
    else options.startLive(view);
    focus();
  }

  async function refresh() {
    const view = options.current();
    if (!options.isCurrent(view)) {
      finishReceipt();
      return;
    }
    const key = view.key, connection = options.connection(key), identity = sessionIdentity(view);
    // A live connection can be replaced without creating a new terminal view.
    // A directory poll may supersede the receipt's read. Follow the newest
    // request only while the view, attachment and generation are continuous.
    if (receipt && (receipt.view !== view || receipt.identity !== identity || receipt.sequence !== view.sessionsSeq
        || connection !== view.connectionId || options.selected() !== key)) {
      finishReceipt();
    }
    if (connection && connection !== view.connectionId) return;
    const sequence = ++view.sessionsSeq;
    if (receipt) receipt.sequence = sequence;
    let applied = false;
    const query = '/api/sessions?key=' + encodeURIComponent(key) + '&serial=' + encodeURIComponent(view.serial || '')
      + (connection ? '&connection_id=' + encodeURIComponent(connection) : '');
    try {
      const response = await fetch(query, {cache:'no-store'});
      if (!response.ok) return;
      const data: SessionListReply = await response.json();
      if (!options.isCurrent(view) || sequence !== view.sessionsSeq || identity !== sessionIdentity(view)
        || connection !== options.connection(key) || !Array.isArray(data.sessions) || (data.key && data.key !== key)) return;
      const archives = sessions.filter(session => session.kind === 'log');
      sessions = data.sessions.concat(archives);
      if (!find(view.sid)) open('serial');
      else options.renderTabs();
      applied = true;
      return true;
    } catch {
      // Keep the current terminal and its tabs during a transient read failure.
    } finally {
      if (receipt?.view === view && receipt.sequence === sequence) finishReceipt(applied ? sequence : undefined);
    }
  }

  async function openObserved(sid: string, connectionId: string) {
    const view = options.current();
    finishReceipt();
    if (!options.isCurrent(view) || !connectionId) return false;
    const identity = sessionIdentity(view);
    const current = () => options.isCurrent(view) && options.selected() === view.key && identity === sessionIdentity(view)
      && options.connection(view.key) === connectionId && view.connectionId === connectionId;
    if (!current()) return false;
    const sequence = await new Promise<number | undefined>(resolve => {
      // A stalled station or repeated slow polls must not open a tab much later.
      const timeout = window.setTimeout(() => finishReceipt(), 10000);
      receipt = {view, identity, sequence:view.sessionsSeq,
        resolve(result) { window.clearTimeout(timeout); resolve(result); }};
      void refresh();
    });
    if (sequence === undefined || !current() || sequence !== view.sessionsSeq || find(sid)?.alive !== true) return false;
    open(sid);
    return true;
  }

  return {reset, find, open, openObserved, refresh, sessions: () => sessions, setSessions: (list: Session[]) => { sessions = list; }};
}
