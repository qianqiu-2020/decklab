const deckLabTerminalOutput = (function () {
  interface Target {
    key: string;
    serial?: string;
    sid: string;
    connectionId?: string;
    off: number;
    terminalRevision?: number;
    inputOwnerRevision?: number;
  }

  interface OutputPacket {
    key?: string;
    sid?: string;
    off?: number;
    error?: string;
    alive?: boolean;
    data_b64?: string;
    terminal_snapshot?: object;
  }

  interface Options<Packet extends OutputPacket> {
    browser: Window & typeof globalThis;
    fetch: typeof fetch;
    clientId: string;
    isCurrent(): boolean;
    receiveMetadata(packet: Packet, acceptOwner: boolean): void;
    receiveOutput(packet: Packet): void;
    showStatus(message: string): () => boolean;
  }

  function start<Packet extends OutputPacket>(target: Target, options: Options<Packet>) {
    const {browser, fetch, clientId} = options;
    let active = true;
    let stream: EventSource | undefined;
    let pending: AbortController | undefined;
    let timer: number | undefined;
    let failures = 0, streamFailures = 0;
    let retryStreamAt: number | undefined;
    let failureNotice: (() => boolean) | undefined;

    function isCurrent() { return active && options.isCurrent(); }
    function url(route: string) {
      const query = new URLSearchParams({key:target.key, serial:target.serial || '', sid:target.sid,
        off:String(target.off), screen:'1', terminal_rev:String(target.terminalRevision || 0), client_id:clientId});
      if (target.connectionId) query.set('connection_id', target.connectionId);
      return route + '?' + query;
    }
    function readRecovered() {
      failures = 0;
      if (failureNotice?.()) options.showStatus('');
      failureNotice = undefined;
    }
    function closeStream() {
      stream?.close();
      stream = undefined;
    }

    function openStream() {
      if (!isCurrent()) return;
      if (typeof browser.EventSource !== 'function') { void poll(); return; }
      const source = new browser.EventSource(url('/api/session-events'));
      let received = false;
      stream = source;

      function fallback() {
        if (!isCurrent() || stream !== source) return;
        closeStream();
        // A healthy stream can resume after one successful poll. Older servers
        // without event streaming stay on polling with occasional probes.
        retryStreamAt = performance.now() + (received ? 0 : Math.min(30000, 1000 * 2 ** streamFailures));
        if (!received) streamFailures = Math.min(5, streamFailures + 1);
        void poll();
      }

      source.onmessage = event => {
        if (!isCurrent() || stream !== source) return;
        let packet: Packet | null;
        try { packet = JSON.parse(event.data); } catch { fallback(); return; }
        if (!packet || packet.sid !== target.sid || packet.key !== target.key
            || typeof packet.off !== 'number' || !Number.isSafeInteger(packet.off) || packet.off < 0) {
          fallback(); return;
        }
        if (packet.off < target.off) return;
        received = true;
        streamFailures = 0;
        retryStreamAt = undefined;
        readRecovered();
        options.receiveMetadata(packet, true);
        if (packet.off === target.off && !packet.terminal_snapshot && packet.alive !== false
            && (target.off > 0 || !packet.data_b64)) return;
        target.off = packet.off;
        options.receiveOutput(packet);
        if (packet.alive === false) {
          closeStream();
          retryStreamAt = performance.now();
          timer = browser.setTimeout(poll, 500);
        }
      };
      source.onerror = fallback;
    }

    async function poll() {
      if (!isCurrent()) return;
      const ownerRevision = target.inputOwnerRevision;
      const request = new AbortController();
      pending = request;
      let delay = 10;
      let retryStream = false;
      try {
        const response = await fetch(url('/api/session'), {cache:'no-store', signal:request.signal});
        const packet: Packet | null = await response.json();
        if (!isCurrent()) return;
        if (!response.ok) throw new Error(packet?.error || String(response.status));
        if (!packet || packet.error) throw new Error(packet?.error || 'error');
        if ((packet.key && packet.key !== target.key) || (packet.sid && packet.sid !== target.sid)) {
          throw new Error('会话响应与请求不匹配');
        }
        if (typeof packet.off === 'number' && (!Number.isSafeInteger(packet.off) || packet.off < target.off)) {
          throw new Error('会话读出位置已变化');
        }
        readRecovered();
        if (typeof packet.off === 'number') target.off = packet.off;
        // An in-flight poll cannot undo a newer local ownership receipt.
        options.receiveMetadata(packet, ownerRevision !== undefined && ownerRevision === target.inputOwnerRevision);
        delay = packet.alive === false ? 500 : 10;
        retryStream = packet.alive !== false && retryStreamAt !== undefined && performance.now() >= retryStreamAt;
        options.receiveOutput(packet);
      } catch (error) {
        if (!isCurrent() || request.signal.aborted) return;
        delay = Math.min(8000, 250 * 2 ** failures);
        failures = Math.min(5, failures + 1);
        failureNotice = options.showStatus(' 读取失败：' + (error instanceof Error ? error.message : String(error)));
      } finally {
        pending = undefined;
        // The next poll belongs to this same session and cursor.
        if (isCurrent()) timer = browser.setTimeout(retryStream ? openStream : poll, delay);
      }
    }

    openStream();
    return function stop() {
      active = false;
      pending?.abort();
      closeStream();
      browser.clearTimeout(timer);
    };
  }

  return {start};
})();
