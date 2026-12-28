import {actionDriver, type Hardware} from '../../board-control/model';
import type {FlashProbeResults} from './targets';

/* Recover the original board-control task and its verified USB attachment. */
export const {createControlledDownload, createDownloadPreparation} = (function (browser: Window) {
  'use strict';

  interface Board {key?: string; serial?: string; connection_id?: string; controlled_download_supported?: boolean}
  interface Pending {request_id: string; serial: string; connection_id: string; actor: string}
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
    error?: string;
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
    actor(): string;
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
  const tr = (message: string) => browser.DeckLabI18n?.translate(message) ?? message;
  // The collector refuses board intake while another client owns the console.
  const SERIAL_INPUT_OWNED = 'board input is owned by another client';
  const scope = (board: Board) => ({key:board.key, serial:board.serial, connection_id:board.connection_id});
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const responseStatus = (error: unknown): number | undefined => error && typeof error === 'object' && 'result' in error
    && error.result && 'status' in error && typeof error.status === 'number' ? error.status : undefined;

  function reference(board: Board, actor: string, pending?: Pending | null): Pending | null {
    if (!board.serial) return null;
    const key = 'decklab-controlled-download:' + (actor === 'web' ? '' : actor + ':') + board.serial;
    try {
      if (pending === undefined) {
        const saved: unknown = JSON.parse(browser.sessionStorage?.getItem(key) || 'null');
        if (saved && typeof saved === 'object' && 'serial' in saved && saved.serial === board.serial
            && ('actor' in saved ? saved.actor : 'web') === actor
            && 'connection_id' in saved && typeof saved.connection_id === 'string' && saved.connection_id
            && 'request_id' in saved && typeof saved.request_id === 'string' && /^[A-Za-z0-9_-]{8,100}$/.test(saved.request_id))
          return {serial:saved.serial, connection_id:saved.connection_id, request_id:saved.request_id, actor};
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
      reference(board, pending.actor, null);
      state = null;
      options.uncertain(false);
    }

    async function observe(initial: Task, board: Board, pending: Pending, currentView: () => boolean) {
      const current = () => currentView() && state === pending && options.actor() === pending.actor;
      const started = Date.now();
      const result = await options.watch(initial, {key:'', serial:pending.serial}, value => {
        const targets = value.targets || [];
        if (!current()) return;
        if (value.kind !== 'hardware-enter-download' || value.actor !== pending.actor || value.request_id !== pending.request_id
            || targets.length !== 1 || targets[0]?.serial !== pending.serial || targets[0]?.connection_id !== pending.connection_id)
          throw new Error('任务响应与请求不匹配');
        if (['queued', 'running'].includes(value.state)) {
          const phase = options.phaseLabel(value.progress?.phase || '') || '正在让当前开发板进入下载模式…';
          const elapsed = Math.floor((Date.now() - started) / 1000);
          options.status(elapsed > 0 ? tr(phase) + ' · ' + tr('已用') + ' ' + elapsed + ' ' + tr('秒') : phase);
        } else if (value.state !== 'completed') {
          const recovered = value.result?.recovery_confirmation?.confirmed_stopped === true;
          const stopped = value.result?.cleanup_confirmed === true && value.flash?.recovery_required !== true;
          const rejected = value.outcome === 'not-issued' && value.flash?.recovery_required !== true
            && value.result?.cleanup_confirmed !== false;
          if (recovered || rejected || stopped && value.outcome === 'acknowledged' && value.result?.control?.acknowledged === true)
            clear(board, pending);
        }
      }, current);
      if (!current()) return false;
      const confirmed = result?.flash_target;
      if (typeof confirmed?.target_id !== 'string' || !confirmed.target_id || typeof confirmed.target_generation !== 'string'
          || !confirmed.target_generation || confirmed.serial !== pending.serial) throw new Error(unmatched);
      const targetScope = {target_id:confirmed.target_id, target_generation:confirmed.target_generation, serial:confirmed.serial};
      options.status('正在读取下载设备身份和刷机能力…');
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
      if (preparing || !board || !pending || options.actor() !== pending.actor) return;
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
      const pending = {serial:board.serial, connection_id:board.connection_id, request_id:details.request_id, actor:options.actor()};
      state = pending;
      options.uncertain(true);
      reference(board, pending.actor, pending);
      options.paint();
      let original: {task: Task};
      try {
        original = await options.request('/api/task-start', {...scope(board),
          kind:'hardware-enter-download', actor:'web', wiring_revision:details.wiring_revision, request_id:pending.request_id,
          resolve_flash_target:true, client_id:options.clientId()});
      } catch (error) {
        const status = responseStatus(error);
        if (status !== undefined && status >= 400 && status < 500 && status !== 408) clear(board, pending);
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
      const result = await options.request<Hardware>('/api/hardware?' + query)
        .catch(error => {
          const message = errorText(error);
          throw new Error(tr('读取槽位绑定失败：') + tr(message === 'device connection changed' ? '设备连接已变化，请重新选择设备' : message));
        });
      if (result.actions?.includes('enter-download')) {
        const driver = actionDriver(result, 'enter-download');
        if (driver === null) throw new Error(tr('接线或配置已更新，请重新打开'));
        return driver ? {revision:driver.revision} : result.wiring || {};
      }
      if (result.wiring) throw new Error(tr('已绑定控制槽位，但无法进入下载模式。请检查接线和操作权限。'));
      return null;
    }

    return {scope, submit, resume, readWiring,
      get unresolved() { return !!state; }, get recoverable() { return !!pendingTask(); },
      setLegacy(id: string) { state = id; },
      clearLegacy(id: string) { if (state === id) state = null; },
      reset() { state = null; },
      restore(board: Board) { if (!state) state = reference(board, options.actor()); }
    };
  }

  type Flow = 'normal' | 'fast' | 'ram';
  interface DownloadTarget extends Board, Partial<Target> {generation?: string; recoveryStorage?: string}
  interface DownloadProbe {target?: DownloadTarget; capabilities?: object}
  type FailedTask = FlashTaskReceipt;
  interface Retry {
    taskId: string; attempt?: string; selected: DownloadTarget; sequence: number; page: Board;
    wiring: Wiring; operation?: string; storage: string;
  }
  interface PreparationView {
    page: Board | null; board: DownloadTarget | null; sequence: number; epoch: number; flow: Flow;
    task: FailedTask | null; preparing: boolean; open: boolean; uncertain: boolean; wiring: Wiring | null;
    capabilities: {storage_inventory_supported?: boolean} | null;
  }
  interface PreparationOptions {
    view(): PreparationView;
    request: Options['request'];
    canRecoverBoard(): boolean;
    control: ReturnType<typeof createControlledDownload>;
    targets: {
      enumerate(): Promise<{targets: DownloadTarget[]}>;
      findBoard(targets: DownloadTarget[], page: Board, attempted: FlashProbeResults, current: () => boolean):
        Promise<{target: DownloadTarget; probe?: DownloadProbe} | null>;
      replace(targets: DownloadTarget[]): void;
      manualMessage(preserveBootROM?: boolean): string;
    };
    discover(preserveBootROM: boolean): Promise<boolean>;
    hasTarget(): boolean;
    select(target: DownloadTarget, fresh: boolean, probe?: DownloadProbe): Promise<void>;
    start(payload: Submission & {kind: 'hardware-enter-download'; actor: 'web'}, update: (task: Task) => void): Promise<unknown>;
    confirm(title: string, description: string, label: string): Promise<unknown>;
    confirming(): boolean;
    failedBeforeWriting(task: FailedTask): boolean;
    destination(): string;
    canRead(): boolean;
    readStorage(inventoryOnly: boolean): Promise<unknown>;
    requestId(): string;
    // The console owner records this browser instance, so the retried intake
    // recognizes the takeover as the same client.
    clientId(): string;
    preparing(value: boolean): void;
    paint(): void;
    status(message: string, error?: boolean): void;
    translate(message: string): string;
  }

  const generationOf = (entry: DownloadTarget) => entry.target_generation || entry.generation;
  const knowNoWrite = /\b(?:loader-fsbl-timeout|loader-training-mismatch|loader-superspeed-failed|device-ram-unstable)$/;
  const uncertain = (error: unknown) => !!(error && typeof error === 'object' && 'submissionUnknown' in error && error.submissionUnknown);

  function createDownloadPreparation(options: PreparationOptions) {
    const {control, targets} = options;
    let offer: Retry | null = null, checkedTask = '';

    async function recoverBoard(page: Board, error: unknown, current: () => boolean) {
      if (!options.canRecoverBoard() || !current() || control.unresolved || uncertain(error)) return false;
      const failure = error as {task?: Task; result?: {error?: string; code?: string}} | null;
      const original = failure?.task;
      const reason = original?.error || failure?.result?.error;
      // The serial console can be held by another client while no board lease
      // is involved. Taking that input over is a different decision from
      // clearing a board lease, so it takes its own confirmation.
      if (reason === SERIAL_INPUT_OWNED) return await takeOverConsole(page, current);
      const blocked = reason === 'execution lease requires recovery'
        || reason === 'board execution is owned by another client' || failure?.result?.code === 'lease-recovery';
      if (!blocked || (responseStatus(error) !== 423 && original?.outcome !== 'not-issued')) return false;
      const params = new URLSearchParams({key:page.key || '', serial:page.serial || ''});
      const {input_owner: owner} = await options.request<{
        input_owner?: {scope: string; serial: string; actor: string; state: string; generation: number} | null;
      }>('/api/input-owner?' + params);
      if (!current() || owner?.scope !== 'board' || owner.serial !== page.serial
          || !['active', 'recovery'].includes(owner.state) || !Number.isSafeInteger(owner.generation)
          || owner.generation < 1) return false;
      const notice = options.translate('当前占用者') + ' · ' + owner.actor + '\n'
        + options.translate('请先核实原操作和相关进程已停止。确认后将恢复此板的执行占用并继续进入下载模式。');
      const confirmed = await options.confirm('接管板卡执行占用？', notice, '恢复占用并继续');
      if (confirmed === null || !current() || !options.canRecoverBoard()) return false;
      const result = await options.request<{input_owner?: object | null}>('/api/input-release', {
        ...control.scope(page), actor:'web', scope:'board', expected_generation:owner.generation,
        process_stopped_confirmed:true, reason:'管理员从刷机工作区确认原操作已停止并接管板卡执行占用',
      });
      return current() && result.input_owner === null;
    }

    async function takeOverConsole(page: Board, current: () => boolean) {
      const params = new URLSearchParams({key:page.key || '', serial:page.serial || '', scope:'serial'});
      const {input_owner: owner} = await options.request<{
        input_owner?: {id: string; actor: string; client_id?: string; connection_id?: string} | null;
      }>('/api/input-owner?' + params);
      if (!current() || !owner?.id || typeof owner.id !== 'string' || !owner.actor) return false;
      const notice = options.translate('当前占用者') + ' · ' + owner.actor + '\n'
        + options.translate('确认后将接管该板的串口输入并继续进入下载模式，原占用者的输入会停止，输出仍记录。');
      const confirmed = await options.confirm('接管串口输入？', notice, '接管并继续');
      if (confirmed === null || !current() || !options.canRecoverBoard()) return false;
      const receipt = await options.request<{ok?: boolean; input_owner?: {actor?: string; client_id?: string} | null}>(
        '/api/input-claim', {
          ...control.scope(page), actor:'web', client_id:options.clientId(), takeover:true, expected_owner:owner.id,
        });
      return current() && !!receipt.ok && receipt.input_owner?.actor === 'web'
        && receipt.input_owner?.client_id === options.clientId();
    }

    function matchesRetry(retry: Retry, view: PreparationView): boolean {
      const task = view.task;
      return view.open && view.page === retry.page && view.board === retry.selected && view.sequence === retry.sequence
        && !!task && task.id === retry.taskId && task.flash?.attempt_id === retry.attempt
        && options.failedBeforeWriting(task) && knowNoWrite.test(task.error || '');
    }

    function canReenter(): boolean {
      const view = options.view();
      return !!offer && !view.preparing && !control.unresolved && !view.uncertain && matchesRetry(offer, view);
    }

    async function waitForLegacyUSB(page: Board, previous: Set<string | undefined> | null,
      current: () => boolean, requestId: string): Promise<boolean> {
      if (!current()) return false;
      options.status('正在等待当前开发板的 USB 下载连接…');
      const attempted: FlashProbeResults = new Map();
      const deadline = Date.now() + 20000;
      do {
        const result = await targets.enumerate();
        if (!current()) return false;
        const fresh = previous ? result.targets.filter(target => !previous.has(generationOf(target))) : result.targets;
        const match = await targets.findBoard(fresh, page, attempted, current);
        if (!current()) return false;
        if (match) {
          targets.replace(result.targets);
          await options.select(match.target, true, match.probe);
          if (!current() || !options.hasTarget() || options.view().task) return false;
          control.clearLegacy(requestId);
          return true;
        }
        await new Promise(resolve => setTimeout(resolve, 700));
      } while (current() && Date.now() < deadline);
      throw new Error(options.translate('尚未核对到该板的 USB 身份，请检查原控制任务和刷机线。'));
    }

    async function prepare(operation: Flow, description: string, retry?: Retry, reprepare?: DownloadTarget,
                           preserveBootROM = false): Promise<boolean> {
      const {page, epoch, capabilities, preparing} = options.view();
      if (!retry && !reprepare && options.hasTarget()) return true;
      if (!page) return !!capabilities;
      if (preparing || control.recoverable) return false;
      const controlled = page.controlled_download_supported === true;
      if (reprepare && (!controlled || options.view().board !== reprepare || reprepare.serial !== page.serial)) return false;
      const current = () => {
        const view = options.view();
        return view.open && view.page === page && view.flow === operation && view.epoch === epoch;
      };
      options.preparing(true);
      options.paint();
      try {
        let previous: Set<string | undefined> | null = null;
        if (retry) {
          if (!controlled) {
            const before = await targets.enumerate();
            if (!current()) return false;
            previous = new Set(before.targets.map(generationOf));
            previous.add(generationOf(retry.selected));
          }
          if (!current() || !matchesRetry(retry, options.view())) return false;
        } else if (!reprepare) {
          if (!await options.discover(preserveBootROM) || !current() || options.view().task || options.view().uncertain) return false;
          if (options.hasTarget()) { control.reset(); return true; }
        }
        const wiring = retry?.wiring || (reprepare ? await control.readWiring(page) : options.view().wiring);
        if (reprepare && (!current() || options.view().board !== reprepare || options.view().task || options.view().uncertain))
          return false;
        if (!wiring) throw new Error(options.translate(targets.manualMessage(preserveBootROM)));
        if (control.unresolved) throw new Error(options.translate(unmatched));
        if (!retry && !reprepare && (description || controlled)) {
          const confirmed = await options.confirm('进入下载模式？',
            description || '确认后将重启此板、核对 USB 连接。', '进入下载模式并继续');
          if (confirmed === null || !current() || options.view().task || options.view().uncertain) return false;
        }
        const enterDownload = async () => {
          options.status('正在让当前开发板进入下载模式…');
          const details = {request_id:options.requestId(), wiring_revision:wiring.revision || ''};
          if (controlled) return control.submit(page, details, current);
          control.setLegacy(details.request_id);
          try {
            await options.start({...control.scope(page), ...details, kind:'hardware-enter-download', actor:'web'}, value => {
              if (!['queued', 'running', 'completed'].includes(value.state) && value.outcome === 'not-issued')
                control.clearLegacy(details.request_id);
            });
          } catch (error) {
            const status = responseStatus(error) || 0;
            if (!uncertain(error) && status >= 400 && status < 500) control.clearLegacy(details.request_id);
            throw error;
          }
          return waitForLegacyUSB(page, previous, current, details.request_id);
        };
        try {
          return await enterDownload();
        } catch (error) {
          if (!await recoverBoard(page, error, current)) throw error;
          return await enterDownload();
        }
      } catch (error) {
        if (current()) options.status(uncertain(error) ? '控制请求结果未确认，请先查看原任务。' : errorText(error), true);
        return false;
      } finally {
        options.preparing(false);
        options.paint();
      }
    }

    async function showReenter(): Promise<void> {
      const retry = offer, operation = options.view().flow;
      if (!retry || !canReenter() || options.confirming()) return;
      const confirmed = await options.confirm('重新进入下载模式？',
        '原任务尚未写入。确认后将重启此板并等待 USB 重新连接，镜像选择会保留。', '立即进入下载模式');
      if (confirmed === null || offer !== retry || !canReenter() || !await prepare(operation, '', retry)) return;
      const {board, capabilities} = options.view();
      if (operation === 'normal' && board && options.canRead()
          && (capabilities?.storage_inventory_supported || retry.operation === 'nor-workspace')) {
        board.recoveryStorage = retry.storage;
        await options.readStorage(retry.operation !== 'nor-workspace');
      } else options.status('已重新进入下载模式，可以重试原操作。');
    }

    async function offerReenter(task: FailedTask, selected: DownloadTarget, sequence: number): Promise<void> {
      const {page, open} = options.view();
      if (!page?.connection_id || !open || checkedTask === task.id
          || !options.failedBeforeWriting(task) || !knowNoWrite.test(task.error || '')) return;
      checkedTask = task.id;
      const wiring = await control.readWiring(page).catch(() => null);
      if (!wiring) return;
      const retry = {taskId:task.id, attempt:task.flash?.attempt_id, selected, sequence, page, wiring,
        operation:task.flash?.operation, storage:options.destination() || task.flash?.plan?.target_storage
          || task.flash?.preview_intent?.target_storage || ''};
      if (!matchesRetry(retry, options.view())) return;
      offer = retry;
      options.paint();
      void showReenter();
    }

    return {prepare, prepareSequence(description: string, preserveBootROM: boolean) {
      return prepare('normal', description, undefined, undefined, preserveBootROM);
    }, canReenter, showReenter, offerReenter, reset(recheck = false) {
      offer = null;
      if (recheck) checkedTask = '';
    }};
  }

  return {createControlledDownload, createDownloadPreparation};
})(window);
