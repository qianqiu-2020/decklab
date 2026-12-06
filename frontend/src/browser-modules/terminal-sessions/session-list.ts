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
  function reset() { sessions = [{sid:'serial', kind:'serial'}]; }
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
    if (!options.isCurrent(view)) return;
    const key = view.key, connection = options.connection(key), identity = sessionIdentity(view);
    // A live connection can be replaced without creating a new terminal view.
    if (connection && connection !== view.connectionId) return;
    const sequence = ++view.sessionsSeq;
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
      return true;
    } catch {
      // Keep the current terminal and its tabs during a transient read failure.
    }
  }

  async function openObserved(sid: string, connectionId: string) {
    const view = options.current();
    const current = () => options.isCurrent(view) && options.connection(view.key) === connectionId
      && view.connectionId === connectionId;
    if (!current() || !await refresh() || !current() || !find(sid)?.alive) return false;
    open(sid);
    return true;
  }

  return {reset, find, open, openObserved, refresh, sessions: () => sessions, setSessions: (list: Session[]) => { sessions = list; }};
}
