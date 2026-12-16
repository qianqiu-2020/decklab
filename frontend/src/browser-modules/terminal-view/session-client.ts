import type {Geometry, ResizeReceipt, SendReceipt, View} from './model';

type Target = Pick<View, 'key' | 'serial' | 'connectionId' | 'sid'>;
type ResizeOptions = Geometry & {observed_off?: number; automatic?: boolean; presentation?: boolean};

export function createSessionClient(fetch: typeof window.fetch) {
  function post(view: Target, route: string, fields: ResizeOptions | {data: string}, signal?: AbortSignal) {
    return fetch(route, {
      signal,
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({
        key: view.key, serial: view.serial, connection_id: view.connectionId,
        sid: view.sid, ...fields,
      }),
    });
  }

  async function send(view: Target, data: string, signal?: AbortSignal): Promise<SendReceipt> {
    const response = await post(view, '/api/session-send', {data}, signal);
    const receipt: SendReceipt = await response.json();
    if (response.ok === false) {
      receipt.ok = false;
      if (response.status >= 500 && !receipt.outcome) receipt.outcome = 'unknown';
    }
    return receipt;
  }

  async function resize(view: Target, options: ResizeOptions): Promise<ResizeReceipt> {
    return (await post(view, '/api/session-resize', options)).json();
  }

  return {send, resize};
}
