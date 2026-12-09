import {errorText, randomId, request, selectionPath, type ProjectCredential} from './client';
import type {Command, Receipt} from './model';

interface Watch {
  allocationId: string; sid: string; off: number; commandId: string; requestId: string; decoder: TextDecoder;
  controller: AbortController | null; timer: number; text: string; retryReceipt: (() => void) | null;
}

export interface TerminalObservation {running: boolean; text: string}

export function outputBytes(encoded: string) {
  return Uint8Array.from(atob(encoded), char => char.charCodeAt(0));
}

export function createTerminalWatch({canWatch, output, changed, message}: {
  canWatch(allocationId: string): boolean;
  output(): HTMLPreElement | null;
  changed(): void;
  message(text: string, error?: boolean): void;
}) {
  let watch: Watch | null = null;
  let receiptRevision = 0;

  function stopWatching(clear = false) {
    if (watch) {
      window.clearTimeout(watch.timer);
      watch.retryReceipt = null;
      watch.controller?.abort();
      watch.controller = null;
    }
    if (clear) watch = null;
  }

  function nextRead(credential: ProjectCredential, current: Watch, signal: AbortSignal, delay = 0, waitingForReceipt = false) {
    current.retryReceipt = waitingForReceipt ? () => {
      window.clearTimeout(current.timer);
      nextRead(credential, current, signal);
    } : null;
    current.timer = window.setTimeout(async () => {
      current.retryReceipt = null;
      if (signal.aborted || watch !== current) return;
      if (document.hidden || !canWatch(current.allocationId)) {
        stopWatching(!canWatch(current.allocationId));
        changed();
        return;
      }
      try {
        // Keep the original read key until its result is known, including across a pause.
        const path = selectionPath(current.allocationId) + '/commands';
        const observedRevision = receiptRevision;
        const result = current.commandId
          ? await request<{command: Command}>(credential, path + '/' + current.commandId, undefined, signal)
          : await request<{command: Command}>(credential, path,
            {request_id: current.requestId, kind: 'terminal-read', args: {session_id: current.sid, offset: current.off}}, signal);
        if (signal.aborted || watch !== current) return;
        if (!canWatch(current.allocationId)) {
          stopWatching(true);
          changed();
          return;
        }
        const entry = result.command;
        if (entry?.allocation_id !== current.allocationId || entry.kind !== 'terminal-read' || !/^[0-9a-f]{32}$/.test(entry.id)
            || current.commandId && entry.id !== current.commandId) throw new Error('读取回执与当前请求不符');
        current.commandId = entry.id;
        if (entry.status === 'queued' || entry.status === 'sent') {
          nextRead(credential, current, signal, observedRevision === receiptRevision ? 900 : 0, true);
          return;
        }
        const receipt = entry.result;
        if (entry.status !== 'ok' || receipt?.session_id !== current.sid || typeof receipt.data_b64 !== 'string') {
          throw new Error(receipt?.error || '工位未确认此次读取');
        }
        const bytes = outputBytes(receipt.data_b64);
        const off = receipt.off;
        if (typeof off !== 'number' || !Number.isSafeInteger(off) || off - bytes.length < current.off
            || (off - bytes.length > current.off) !== receipt.gap) throw new Error('终端输出偏移与回执不符');
        const end = receipt.alive === false && bytes.length < 16384;
        let text = receipt.gap ? current.decoder.decode() + '\n[部分输出已超出会话缓冲区]\n' : '';
        text += current.decoder.decode(bytes, {stream: !end});
        if (text) {
          const pre = output();
          const atEnd = pre && pre.scrollHeight - pre.clientHeight - pre.scrollTop < 12;
          current.text = (current.text + text).slice(-65536);
          changed();
          if (pre && atEnd) pre.scrollTop = pre.scrollHeight;
        }
        current.off = off;
        current.commandId = '';
        current.requestId = randomId();
        if (end) {
          stopWatching();
          message('终端会话已结束。');
          return;
        }
        nextRead(credential, current, signal, bytes.length ? 200 : 2000);
      } catch (error) {
        if (!signal.aborted && watch === current) {
          stopWatching();
          message('持续旁观已暂停 · ' + errorText(error), true);
        }
      }
    }, delay);
  }

  function toggle(credential: ProjectCredential, allocationId: string, receipt: Receipt) {
    if (watch?.controller) {
      stopWatching();
      changed();
      return;
    }
    if (!receipt.session_id || !canWatch(allocationId) || document.hidden) return;
    if (!watch) {
      watch = {allocationId, sid: receipt.session_id, off: receipt.off || 0, commandId: '', requestId: randomId(),
        decoder: new TextDecoder(), controller: null, timer: 0, text: '', retryReceipt: null};
      if (typeof receipt.data_b64 === 'string') {
        watch.text = watch.decoder.decode(outputBytes(receipt.data_b64), {stream: true});
      }
    }
    watch.controller = new AbortController();
    changed();
    nextRead(credential, watch, watch.controller.signal);
  }

  return {
    stop:stopWatching,
    toggle,
    receiptChanged() {
      receiptRevision++;
      watch?.retryReceipt?.();
    },
    view:(): TerminalObservation | null => watch && {running:!!watch.controller, text:watch.text},
  };
}
