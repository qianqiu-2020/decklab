import {taskRequestId} from '../tasks/client';
import type {Inventory} from './model';

export type Command =
  | {action:'open'; channel:string; revision:string; generation:string; serial?:string; connection_id?:string}
  | {action:'call'; session_id:string; operation:string; params:Record<string, string | number | boolean>}
  | {action:'renew' | 'close'; session_id:string}
  | {action:'bind'; channel:string; revision:string; serial?:string; connection_id?:string; display:'station' | 'device'}
  | {action:'recover'; session_id:string; process_stopped_confirmed:true};

export interface Receipt {
  request_id: string;
  state: 'running' | 'completed' | 'failed' | 'unknown';
  action?: Command['action'];
  expires?: number;
  error?: string;
  result?: unknown;
}

// Never persist actions, their parameters, session handles or driver output.
// sessionStorage is copied when duplicating a tab. Reuse this client only
// on reload, leaving all other input and reservation identities per page.
const storageKey = 'decklab.extension-channels';
export function createChannelClient(browser: Window) {
  let client = browser.DeckLabUI.clientId;
  const pending = new Map<string,string>();
  try {
    const navigation = browser.performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming;
    if (navigation?.type === 'reload') {
      const data = JSON.parse(browser.sessionStorage.getItem(storageKey) || '{}');
      if (typeof data.client === 'string' && /^[a-zA-Z0-9_-]{1,80}$/.test(data.client)) {
        client = data.client;
        for (const [id, value] of Object.entries(data.pending || {})) {
          if (typeof value === 'string' && /^[0-9a-f]{32}$/.test(value)) pending.set(id, value);
        }
      }
    }
  } catch (_) { /* Without tab storage, retain receipts only in this page. */ }
  function save() {
    try {
      browser.sessionStorage.setItem(storageKey, JSON.stringify({client, pending:Object.fromEntries(pending)}));
    } catch (_) { /* Private browsing may block tab storage. */ }
  }
  save();

  async function post(body: object) {
    const controller = new AbortController();
    // The Web relay allows up to 180 s for discovery and attachment.
    const timeout = setTimeout(() => controller.abort(), 185000);
    try {
      const response = await browser.fetch('/api/channels', {method:'POST', cache:'no-store', signal:controller.signal,
        headers:{'Content-Type':'application/json', 'X-DeckLab-Client-Id':client}, body:JSON.stringify({...body, client_id:client})});
      const data = await response.json();
      return {data, status:response.status};
    } finally {
      clearTimeout(timeout);
    }
  }

  async function list(channel?: string, serial?: string, connection_id?: string): Promise<Inventory> {
    const {data, status} = await post({action:'list', channel, serial, connection_id});
    if (status !== 200 || data?.error || !Array.isArray(data?.channels)) {
      throw new Error(data?.error || '无法检测扩展通路');
    }
    return data;
  }

  async function query(request_id: string, command?: Command): Promise<Receipt> {
    try {
      const {data, status} = await post({...(command ?? {action:'status'}), request_id});
      if (data?.request_id === request_id && ['running','completed','failed','unknown'].includes(data.state) &&
          ['open','call','renew','close','recover','bind'].includes(data.action) && (!command || data.action === command.action) &&
          (data.action !== 'open' || data.state !== 'completed' || /^[0-9a-f]{24}$/.test(data.session_id)) &&
          (!command || !('session_id' in command) || !data.session_id || data.session_id === command.session_id)) return data;
      if (command && status >= 400 && status < 500 && status !== 408 && !data?.request_id && typeof data?.error === 'string') {
        return {request_id, state:'failed', error:data.error};
      }
    } catch (_) { /* An interrupted response may have committed. Only ask for the original receipt. */ }
    return command ? query(request_id) : {request_id, state:'unknown'};
  }
  function request(channel: string, command?: Command) {
    const existing = pending.get(channel);
    if (existing) return query(existing);
    if (!command) throw new Error('没有待查询的通路请求');
    const id = taskRequestId();
    pending.set(channel, id);
    save();
    return query(id, command);
  }
  function acknowledge(channel: string, requestId: string) {
    if (requestId !== pending.get(channel)) return;
    pending.delete(channel);
    save();
  }
  return {list, request, acknowledge, pending};
}
