/* Recover the owner's original board-control task and its verified USB attachment. */
(function (browser: Window) {
  'use strict';

  interface Board {key?: string; serial?: string; connection_id?: string}
  interface Pending {request_id: string; serial: string; connection_id: string}
  interface Target {target_id: string; target_generation: string; serial: string}
  interface Attachment extends Target {board_serial?: string; present?: boolean}
  interface Result {
    flash_target?: Partial<Target>;
    recovery_confirmation?: {confirmed_stopped?: boolean};
    cleanup_confirmed?: boolean;
    control?: {acknowledged?: boolean};
  }
  interface Task {
    id: string;
    kind: string;
    actor?: string;
    request_id?: string;
    targets?: Board[];
    state: string;
    progress?: {phase?: string};
    result?: Result;
    flash?: {recovery_required?: boolean};
    outcome?: string;
  }
  interface Wiring {revision?: string}
  interface Submission {request_id: string; wiring_revision: string}
  interface View {
    pageBoard: Board | null;
    board: Partial<Target> | null;
    epoch: number;
    open: boolean;
    preparing: boolean;
    task: object | null;
  }
  interface Options {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    watch(task: Task, scope: {key: string; serial: string}, report: (task: Task) => void, current: () => boolean): Promise<Result | null>;
    query(target: Target): string;
    clientId(): string;
    view(): View;
    hasTarget(): boolean;
    phaseLabel(phase: string): string | undefined;
    preparing(value: boolean): void;
    uncertain(value: boolean): void;
    status(message: string, error?: boolean): void;
    paint(): void;
    remember(target: Attachment): void;
    select(target: Attachment, capabilities: object): Promise<void>;
  }

  const lostLink = '原 USB 刷机连接已变化，请重新检测设备并提交刷机。';
  const unmatched = '尚未核对到该板的 USB 身份，请检查原控制任务和刷机线。';
  const scope = (board: Board) => ({key:board.key, serial:board.serial, connection_id:board.connection_id});
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const responseStatus = (error: unknown): number | undefined => error && typeof error === 'object' && 'result' in error
    && error.result && 'status' in error && typeof error.status === 'number' ? error.status : undefined;

  function reference(board: Board, pending?: Pending | null): Pending | null {
    if (!board.serial) return null;
    const key = 'decklab-controlled-download:' + board.serial;
    try {
      if (pending === undefined) {
        const saved: unknown = JSON.parse(browser.sessionStorage?.getItem(key) || 'null');
        if (saved && typeof saved === 'object' && 'serial' in saved && saved.serial === board.serial
            && 'connection_id' in saved && typeof saved.connection_id === 'string' && saved.connection_id
            && 'request_id' in saved && typeof saved.request_id === 'string' && /^[A-Za-z0-9_-]{8,100}$/.test(saved.request_id))
          return {serial:saved.serial, connection_id:saved.connection_id, request_id:saved.request_id};
      } else if (pending) browser.sessionStorage?.setItem(key, JSON.stringify(pending));
      else browser.sessionStorage?.removeItem(key);
    } catch (_) { /* The collector still fences unresolved attempts. */ }
    return null;
  }

  function createControlledDownload(options: Options) {
    let state: Pending | string | null = null;
    function pendingTask() { return state && typeof state === 'object' ? state : null; }

    function clear(board: Board, pending: Pending) {
      if (state !== pending) return;
      reference(board, null);
      state = null;
      options.uncertain(false);
    }

    async function observe(initial: Task, board: Board, pending: Pending, currentView: () => boolean) {
      const current = () => currentView() && state === pending;
      const result = await options.watch(initial, {key:'', serial:pending.serial}, value => {
        const targets = value.targets || [];
        if (!current()) return;
        if (value.kind !== 'hardware-enter-download' || value.actor !== 'web' || value.request_id !== pending.request_id
            || targets.length !== 1 || targets[0]?.serial !== pending.serial || targets[0]?.connection_id !== pending.connection_id)
          throw new Error('任务响应与请求不匹配');
        if (['queued', 'running'].includes(value.state)) {
          options.status(options.phaseLabel(value.progress?.phase || '') || '正在让当前开发板进入下载模式…');
        } else if (value.state !== 'completed') {
          const recovered = value.result?.recovery_confirmation?.confirmed_stopped === true;
          const stopped = value.result?.cleanup_confirmed === true && value.flash?.recovery_required !== true;
          const known = value.outcome === 'not-issued' || value.outcome === 'acknowledged' && value.result?.control?.acknowledged === true;
          if (recovered || stopped && known) clear(board, pending);
        }
      }, current);
      if (!current()) return false;
      const confirmed = result?.flash_target;
      if (typeof confirmed?.target_id !== 'string' || !confirmed.target_id || typeof confirmed.target_generation !== 'string'
          || !confirmed.target_generation || confirmed.serial !== pending.serial) throw new Error(unmatched);
      const targetScope = {target_id:confirmed.target_id, target_generation:confirmed.target_generation, serial:confirmed.serial};
      let reply: {capabilities?: Attachment} & Partial<Attachment>;
      try { reply = await options.request('/api/flash-capabilities?' + options.query(targetScope).slice(1)); }
      catch (error) {
        if (current() && [404, 409].includes(responseStatus(error) || 0)) {
          clear(board, pending);
          throw new Error(lostLink);
        }
        throw error;
      }
      if (!current()) return false;
      const latest = reply.capabilities || reply;
      if (latest.target_id !== confirmed.target_id || latest.target_generation !== confirmed.target_generation
          || latest.board_serial !== pending.serial || latest.serial && latest.serial !== pending.serial || latest.present !== true)
        throw new Error(lostLink);
      const target = {...latest, ...confirmed, ...targetScope};
      options.remember(target);
      await options.select(target, latest);
      if (!current()) return false;
      const view = options.view();
      if (!options.hasTarget() || view.board?.target_id !== target.target_id || view.board?.target_generation !== target.target_generation)
        throw new Error(lostLink);
      clear(board, pending);
      options.paint();
      return !view.task;
    }

    async function resume() {
      const {pageBoard:board, epoch, preparing} = options.view(), pending = pendingTask();
      if (preparing || !board || !pending) return;
      const current = () => {
        const view = options.view();
        return view.open && view.pageBoard === board && epoch === view.epoch;
      };
      options.preparing(true);
      options.uncertain(true);
      options.paint();
      options.status('正在读取任务…');
      try {
        // Reuse the saved request and original UART attachment, even after the UI reconnects.
        const {task} = await options.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(pending.request_id)
          + '&serial=' + encodeURIComponent(pending.serial));
        if (current() && state === pending && await observe(task, board, pending, current)) options.status('已进入下载模式。');
      } catch (error) { if (current()) options.status(errorText(error), true); }
      finally { options.preparing(false); options.paint(); }
    }

    async function submit(board: Board, details: Submission, current: () => boolean) {
      if (!board.serial || !board.connection_id || state || !current()) return false;
      const pending = {serial:board.serial, connection_id:board.connection_id, request_id:details.request_id};
      state = pending;
      options.uncertain(true);
      reference(board, pending);
      options.paint();
      let original: {task: Task};
      try {
        original = await options.request('/api/task-start', {...scope(board),
          kind:'hardware-enter-download', actor:'web', wiring_revision:details.wiring_revision, request_id:pending.request_id,
          resolve_flash_target:true, client_id:options.clientId()});
      } catch (error) {
        const status = responseStatus(error);
        if (status !== undefined && status >= 400 && status < 500) clear(board, pending);
        else {
          if (current()) options.status('控制请求结果未确认，请先查看原任务。', true);
          return false;
        }
        throw error;
      }
      return current() && state === pending && await observe(original.task, board, pending, current);
    }

    async function readWiring(board: Board): Promise<Wiring | null> {
      if (!board.connection_id) return null;
      const query = Object.entries(scope(board)).map(([key, value]) => key + '=' + encodeURIComponent(String(value))).join('&');
      const result = await options.request<{actions?: string[]; wiring?: Wiring}>('/api/hardware?' + query);
      return result.actions?.includes('enter-download') ? result.wiring || {} : null;
    }

    return {scope, submit, resume, readWiring,
      get unresolved() { return !!state; }, get recoverable() { return !!pendingTask(); },
      setLegacy(id: string) { state = id; },
      clearLegacy(id: string) { if (state === id) state = null; },
      reset() { state = null; },
      restore(board: Board) { if (!state) state = reference(board); }
    };
  }

  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createControlledDownload});
})(window);
