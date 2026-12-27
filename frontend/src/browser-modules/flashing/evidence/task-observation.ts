import {matchesCardRequest} from './media';
import {confirmAttempt} from '../../tasks/recovery';
import type {FlashRecoveryBinding} from './workspace';


/* Track the admitted task, its USB scope and the receipts for explicit recovery actions. */
export const {createTaskObservation} = (function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  type Board = FlashBoard;
  type Task = FlashTaskReceipt;
  interface Event {event?: string; partition?: string; usb_link_speed?: number}
  interface EventPage {events?: Event[]; next_after?: number; has_more?: boolean; truncated_before?: boolean}
  interface View {board: Board | null; plan?: FlashPlanReceipt | null; task: Task | null; preview: Task | null; sequence: number; busy: boolean;
    flow: Flow; open: boolean; hasCapabilities: boolean; requestId: string}
  interface Options {
    view(): View;
    current(board: Board | null, sequence: number): boolean;
    query(board: Board): string;
    scope(board: Board): object;
    request<T extends object>(url: string, payload?: object, settings?: RequestInit): Promise<T>;
    operationReference(board: Board, value?: string | null): string | null;
    setFlow(flow: Flow): void;
    retainedTask(task: Task): boolean;
    streamPreparation(task: Task): boolean;
    preparedStream(task: Task, board: Board): FlashStreamPreparationReceipt | null;
    fastPreparationBlocks(task: Task | null): boolean;
    resetCancelled(board: Board, redetect: boolean): void;
    clearCapabilities(): void;
    adoptCapabilities(capabilities: FlashCapabilities, task: Task): void;
    renderTask(task: Task): void;
    showPrepared(prepared: FlashStreamPreparationReceipt): void;
    offerReenter(task: Task, board: Board, sequence: number): void;
    observeInventory(task: Task, board: Board, sequence: number): boolean;
    adoptOriginal(): void;
    translate(message: string): string;
    status(message: string, error?: boolean): void;
    busy(value: boolean): void;
    paint(): void;
    recoveryActor(task: Task, board: Board): string;
    maySkip(): boolean;
    trace: {
      reset(): void; startPage(truncated: boolean): void; append(event: Event): void;
      flush(task: Task, stream: boolean): void; error(message: string): void;
      rememberStream(event: Event): void;
    };
  }

  const active = (task: Task) => task.state === 'queued' || task.state === 'running';
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const statusCode = (error: unknown) => error && typeof error === 'object' && 'status' in error ? Number(error.status) : 0;
  const hasResponse = (error: unknown) => !!(error && typeof error === 'object' && 'result' in error && error.result);
  const beforeWrite = (task: Task) => task.state === 'cancelled' && !task.flash?.recovery_required &&
    (task.flash?.write_result === 'not-started' || !task.flash?.write_result && task.flash?.operation === 'nor-workspace' && !task.flash.selection_request);

  function restoreScope(task: Task, board: Board) {
    const targets = task.flash_targets || [];
    // A task recovered through its UART still owns the original USB attachment.
    const adopted = !board.target_id && targets.length === 1 && !!targets[0].target_id;
    if (adopted) {
      board.serialIdentity = board.serial || board.key;
      board.target_id = targets[0].target_id;
    }
    const snapshot = targets.find(target => target.target_id === board.target_id);
    if (!snapshot) return false;
    board.target_generation = snapshot.generation || snapshot.target_generation;
    const details = task.flash;
    if (details?.native_execute === 'native-ready-flash-v1' && details.bootrom_workspace === true
        && details.prepared_loader_observed === true && details.target_id === board.target_id
        && details.target_generation === board.target_generation && /^[0-9a-f]{24}$/.test(details.prepared_target_generation || ''))
      board.target_generation = details.prepared_target_generation;
    const serials = task.board_targets || [], serial = serials[0];
    board.serial = typeof details?.request_serial === 'string' ? details.request_serial
      : serials.length === 1 ? typeof serial === 'string' ? serial : serial.serial || '' : '';
    board.observingTask = true;
    return adopted;
  }

  function createTaskObservation(options: Options) {
    let cursor = 0, pollRevision = 0;
    let eventRead: {board: Board; sequence: number; taskId: string; refresh: boolean; controller: AbortController} | null = null;
    let pollTimer: number | undefined;
    let pendingCancel: {board: Board | null; sequence: number; id: string} | null = null;

    function stopPolling() {
      ++pollRevision;
      clearTimeout(pollTimer);
    }

    function resetTrace() {
      cursor = 0;
      eventRead?.controller.abort();
      eventRead = null;
      options.trace.reset();
    }

    function matches(board: Board | null, sequence: number, id: string) {
      return options.current(board, sequence) && options.view().task?.id === id;
    }

    // Polling can already have shown the final result before the cancel or skip response arrives.
    function pendingAction(board: Board | null, sequence: number, id: string, preview = false) {
      const view = options.view(), latest = preview ? view.preview : view.task;
      return options.current(board, sequence) && latest?.id === id && active(latest);
    }

    async function loadEvents(board: Board, sequence: number, task: Task) {
      if (eventRead?.board === board && eventRead.sequence === sequence && eventRead.taskId === task.id) {
        // A newer snapshot may be terminal. Fetch its remaining events after the current pages finish.
        eventRead.refresh = true;
        return;
      }
      eventRead?.controller.abort();
      const reading = {board, sequence, taskId:task.id, refresh:false, controller:new AbortController()};
      eventRead = reading;
      const stream = task.flash?.operation === 'stream';
      const current = () => eventRead === reading && matches(board, sequence, task.id);
      try {
        let page: EventPage;
        do {
          page = await options.request('/api/flash-events?id=' + encodeURIComponent(task.id) + '&after=' + cursor + options.query(board),
            undefined, {signal:reading.controller.signal});
          if (!current()) return;
          options.trace.startPage(!!page.truncated_before);
          for (const event of page.events || []) {
            if (stream && !options.view().task?.progress?.stream && event.event === 'progress') options.trace.rememberStream(event);
            options.trace.append(event);
          }
          const next = page.next_after ?? cursor;
          if (next <= cursor) break;
          cursor = next;
        } while (page.has_more);
        const currentTask = options.view().task;
        if (currentTask) options.trace.flush(currentTask, stream);
        options.paint();
      } catch (error) {
        if (current()) options.trace.error(errorText(error));
      } finally {
        if (eventRead === reading) {
          const latest = current() ? options.view().task : null;
          eventRead = null;
          if (reading.refresh && latest) void loadEvents(board, sequence, latest);
        }
      }
    }

    async function restoreCachedCapabilities(task: Task, board: Board, sequence: number) {
      try {
        // Query cached capabilities without probing USB or replacing the saved write scope.
        const result = await options.request<FlashTargetProbe>('/api/flash-capabilities?target_id=' + encodeURIComponent(board.target_id || '')
          + (board.serial ? '&serial=' + encodeURIComponent(board.serial) : ''));
        if (!matches(board, sequence, task.id) || options.view().hasCapabilities) return;
        options.adoptCapabilities(result.capabilities || result, task);
      } catch (error) {
        if (matches(board, sequence, task.id))
          options.status(options.translate('能力读取失败，请重新打开刷机面板：') + errorText(error), true);
      }
    }

    function observe(task: Task, board: Board, sequence: number) {
      if (!options.current(board, sequence) || !task?.id) return;
      stopPolling();
      if (task.kind === 'ram-boot') options.setFlow('ram');
      else if (task.flash?.operation === 'stream' || options.streamPreparation(task)) options.setFlow('fast');
      const view = options.view();
      const prepared = options.preparedStream(task, board);
      const request = task.request_id || task.flash?.request_id;
      if (request) {
        const original = 'write/' + request;
        if (options.retainedTask(task) || prepared) options.operationReference(board, original);
        else if (view.open && options.operationReference(board) === original) options.operationReference(board, null);
      }
      if (beforeWrite(task)) {
        const redetect = !!(board.target_id && (options.streamPreparation(task) || options.fastPreparationBlocks(view.task)
          || view.flow === 'normal' && task.flash?.operation === 'nor-workspace'));
        options.resetCancelled(board, redetect);
        return;
      }
      let restoring = !view.hasCapabilities && view.task?.id !== task.id && !!board.target_id;
      if (restoreScope(task, board)) {
        options.clearCapabilities();
        restoring = true;
      }
      if (view.task && view.task.id !== task.id) resetTrace();
      if (prepared) {
        // Keep discoveryGeneration as the original attachment fence. The
        // completed receipt now describes a different live USB connection.
        board.target_generation = prepared.target_generation;
        if (board.mode === 'bootrom') delete board.usb_link_speed;
        board.mode = 'loader';
        if (task.flash?.bootrom_chip === 'k1') board.diskDetails = task.flash.storage_inventory;
      }
      options.renderTask(task);
      void loadEvents(board, sequence, task);
      if (prepared) options.showPrepared(prepared);
      options.offerReenter(task, board, sequence);
      if (options.observeInventory(task, board, sequence)) return;
      if (restoring) void restoreCachedCapabilities(task, board, sequence);
      if (!active(task)) return;

      const revision = pollRevision;
      const current = () => revision === pollRevision && matches(board, sequence, task.id);
      async function poll() {
        if (!current()) return;
        try {
          const {task: receipt} = await options.request<{task?: Task}>('/api/task?id=' + encodeURIComponent(task.id) + options.query(board));
          if (!current()) return;
          if (receipt?.id !== task.id) throw new Error('任务响应与请求不匹配');
          observe(receipt, board, sequence);
        } catch (error) {
          if (!current()) return;
          options.status('任务查询失败：' + errorText(error));
          if (![401, 403, 404].includes(statusCode(error))) pollTimer = setTimeout(poll, 2000);
        }
      }
      pollTimer = setTimeout(poll, 1000);
    }

    async function findOriginal(board: Board, sequence: number, requestId: string) {
      const current = () => options.current(board, sequence) && options.view().requestId === requestId;
      const missing = '未找到原刷机任务；请在任务记录中核实，勿直接重新提交。';
      if (!current() || options.view().busy) return;
      if (!requestId) { options.status(missing); return; }
      options.busy(true);
      options.paint();
      try {
        const {task} = await options.request<{task?: Task}>('/api/task?request_id=' + encodeURIComponent(requestId) + options.query(board));
        if (!current()) return;
        const echoed = [task?.request_id, task?.flash?.request_id].filter(Boolean);
        if (!task?.id || task.kind !== 'flash' || !echoed.length || echoed.some(value => value !== requestId)
            || !matchesCardRequest(task, options.view().plan, requestId))
          throw new Error(options.translate('任务响应与请求不匹配'));
        options.adoptOriginal();
        observe(task, board, sequence);
      } catch (error) { if (current()) options.status(statusCode(error) === 404 ? missing : errorText(error)); }
      finally { if (current()) { options.busy(false); options.paint(); } }
    }

    async function release(binding: FlashRecoveryBinding, reason: string) {
      const {board, task, sequence, busy} = options.view();
      if (busy || !board || !task?.flash?.recovery_required || !binding.attemptId || binding.taskId !== task.id
          || binding.attemptId !== task.flash.attempt_id || active(task)) return;
      const actor = options.recoveryActor(task, board);
      if (!actor) return;
      const current = () => matches(board, sequence, task.id) && options.view().task?.flash?.attempt_id === binding.attemptId;
      options.busy(true);
      options.paint();
      options.status('正在核对并释放恢复占用…');
      try {
        const url = '/api/task?id=' + encodeURIComponent(task.id) + options.query(board);
        const receipt = await confirmAttempt(options.request, task, options.scope(board), url, reason, actor);
        if (!current()) return;
        observe(receipt, board, sequence);
        options.status('已释放恢复占用；这不表示写入成功，原任务结果保持不变。');
      } catch (error) { if (current()) options.status(errorText(error)); }
      finally { if (options.current(board, sequence)) { options.busy(false); options.paint(); } }
    }

    async function skipVerification() {
      const {board, sequence, task} = options.view();
      if (!board || !task || !options.maySkip()) return;
      const current = () => pendingAction(board, sequence, task.id);
      const confirmsSkip = (receipt?: Task): receipt is Task => receipt?.id === task.id
        && receipt.kind === 'flash' && receipt.flash?.verify_skip_requested === true;
      const lookup = '/api/task?id=' + encodeURIComponent(task.id) + options.query(board);
      const unconfirmed = '跳过请求结果未确认；将继续查询原任务。';
      options.busy(true);
      options.paint();
      options.status('正在请求跳过剩余回读校验…');
      try {
        let receipt: Task | undefined;
        try {
          ({task:receipt} = await options.request<{task?: Task}>('/api/flash-selection',
            {...options.scope(board), id:task.id, action:'skip-verification'}));
        } catch (error) {
          const code = statusCode(error);
          if (hasResponse(error) && code >= 400 && code < 500 && code !== 408) throw error;
        }
        if (!current()) return;
        if (!confirmsSkip(receipt)) {
          try { ({task:receipt} = await options.request<{task?: Task}>(lookup)); }
          catch { throw new Error(unconfirmed); }
          if (!current()) return;
          if (!confirmsSkip(receipt)) throw new Error(unconfirmed);
        }
        observe(receipt, board, sequence);
      } catch (error) {
        if (current()) options.status(errorText(error), true);
      } finally { if (options.current(board, sequence)) { options.busy(false); options.paint(); } }
    }

    async function cancel() {
      const {board, sequence, preview, task} = options.view(), original = preview || task;
      if (!original || !preview && !board) return;
      const pending = {board, sequence, id:original.id};
      pendingCancel = pending;
      options.paint();
      const current = () => pendingAction(board, sequence, original.id, !!preview);
      try {
        const payload = !preview && board ? {...options.scope(board), id:original.id} : {id:original.id};
        const {task: receipt} = await options.request<{task?: Task}>('/api/task-cancel', payload);
        if (preview || !board || !current()) return;
        if (receipt?.id !== original.id) throw new Error('取消结果未确认；将继续查询原任务。');
        observe(receipt, board, sequence);
      } catch (error) { if (current()) options.status(errorText(error)); }
      finally {
        if (pendingCancel === pending) {
          pendingCancel = null;
          if (current()) options.paint();
        }
      }
    }

    return {observe, stopPolling, resetTrace, findOriginal, release, skipVerification, cancel,
      get cancelling() {
        const view = options.view(), task = view.preview || view.task;
        return !!pendingCancel && pendingCancel.id === task?.id && options.current(pendingCancel.board, pendingCancel.sequence);
      }
    };
  }

  return {createTaskObservation};
})(window);
