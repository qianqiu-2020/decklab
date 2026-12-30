import {taskRequestId} from '../tasks/client';
import type {Geometry, ResizeReceipt, SendReceipt, View} from './model';

type Target = Pick<View, 'key' | 'serial' | 'connectionId' | 'sid'>;
type ResizeOptions = Geometry & {observed_off?: number; automatic?: boolean; presentation?: boolean};

export function createSessionClient(fetch: typeof window.fetch) {
  function post(view: Target, route: string, fields: ResizeOptions | {data: string; request_id: string}, signal?: AbortSignal) {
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
    const response = await post(view, '/api/session-send', {data, request_id: taskRequestId()}, signal);
    const receipt: SendReceipt = await response.json();
    if (response.ok === false) {
      if (response.status === 503 && receipt.code === 'input-audit-unavailable') {
        // Older collectors returned the pre-write code without an outcome.
        if (receipt.ok === false && receipt.written === undefined &&
            (receipt.outcome === undefined || receipt.outcome === 'not-issued')) {
          receipt.outcome = 'not-issued';
          receipt.error = '工位输入审计不可用，本次未发送。请打开「运行状态」检查审计目录。';
        } else {
          receipt.outcome = 'unknown';
          receipt.error = '请先查看原终端，勿重复发送。';
        }
      } else if (receipt.code === 'input-audit-unconfirmed') {
        receipt.outcome = 'unknown';
        receipt.error = '终端可能已收到输入，审计未确认。请先查看原终端，勿重复发送。';
      }
      receipt.ok = false;
      if (response.status >= 500 && !receipt.outcome) receipt.outcome = 'unknown';
    }
    return receipt;
  }

  async function resize(view: Target, options: ResizeOptions): Promise<ResizeReceipt> {
    if (view.sid !== 'serial' || options.presentation) return (await post(view, '/api/session-resize', options)).json();
    // Keystrokes wait for this short exchange. A lost response must not
    // block typing forever or trigger a second write.
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), 8000);
    try {
      return await (await post(view, '/api/session-resize', options, controller.signal)).json();
    } finally {
      window.clearTimeout(timer);
    }
  }

  return {send, resize};
}
