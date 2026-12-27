import type {FlashImageArtifact} from './image-inputs';
import type {FlashWorkspaceFlow} from './workspace';

/* Stage local images and observe control-machine downloads without issuing flash commands. */
export const {createImageTransfer} = (function (browser: Window) {
  'use strict';

  interface Board {key?: string; serial?: string; target_id?: string; card?: FlashBoard['card']}
  interface Scope extends Board {actor?: string; target_generation?: string}
  interface View {
    board: Board | null; sequence: number; flow: FlashWorkspaceFlow; busy: boolean;
    task: {id: string; state: string; flash?: {operation?: string}} | null;
    awaitingSelection: boolean; readingStorage: boolean; canStageForBoard: boolean;
  }
  interface BoundView extends View {board: Board}
  type Artifact = FlashImageArtifact;
  interface Preparation {id: string; state: string}
  interface Upload {controller: AbortController; sealing: boolean; cleanupFailed: boolean}
  interface Download {
    id: string;
    kind?: string;
    state: string;
    progress?: {done?: number; total?: number};
    error?: string;
    result?: {artifact?: Artifact; preparation_task?: Preparation};
  }
  interface PendingCancel {downloadId: string; view: BoundView}
  interface Options {
    request<T extends object>(url: string, payload?: object, options?: RequestInit): Promise<T>;
    view(): View;
    current(board: Board, sequence: number): boolean;
    scope(board: Board): Scope;
    canUpload(companion: boolean): boolean;
    canDownload(): boolean;
    draft(): {url: string; sha256: string};
    ramSource(file: File): boolean;
    firmwareSource(name: string): boolean;
    newRequestId(): string;
    clientId: string;
    translate(message: string): string;
    errorMessage(error?: string): string | undefined;
    busy(busy: boolean): void;
    repaint(): void;
    invalidate(): void;
    status(message: string, error?: boolean): void;
    progress(label: string, done?: number, total?: number): void;
    notice(label: string): void;
    acceptUpload(artifact: Artifact): void;
    uploaded(artifacts: Artifact[]): void;
    refreshUploadSelection(): void;
    afterUpload(companion: boolean, fileCount: number): Promise<void>;
    downloaded(artifact: Artifact): Promise<void>;
  }

  const running = (item: Download | null) => item?.state === 'queued' || item?.state === 'running';
  const errorText = (error: unknown) => typeof error === 'object' && error && 'message' in error
    ? String(error.message) : String(error);
  const unavailable = (error: unknown) => [401, 403, 404].includes((error as {status?: number} | null)?.status || 0);
  const reconnecting = '暂时无法确认镜像下载状态，正在重新查询原任务…';
  const validDigest = (sha256: string | undefined) => typeof sha256 === 'string' && /^[a-f0-9]{64}$/.test(sha256);
  const chunkSize = 1024 * 1024;

  function reference(board: Board, id?: string | null): string | null {
    try {
      const key = 'decklab-image-download:' + (board.target_id || board.serial || board.key);
      if (id === undefined) return browser.sessionStorage.getItem(key);
      if (id) browser.sessionStorage.setItem(key, id);
      else browser.sessionStorage.removeItem(key);
    } catch (_) { /* Backend download tasks survive when storage is unavailable. */ }
    return null;
  }

  function createImageTransfer(options: Options) {
    const {request, translate, status, progress} = options;
    let active = false;
    let uploadAttempt: Upload | null = null;
    let download: Download | null = null;
    let timer: number | undefined;
    let restore: BoundView | null = null;
    let downloadRequest: {identity: string; id: string} | null = null;
    let autoStarted = '', retry = false;
    let cancellation: PendingCancel | null = null;

    function imageScope(board: Board): Scope {
      const {task, awaitingSelection, readingStorage, canStageForBoard} = options.view();
      // Inventory can share the UI with an image draft without claiming the board for staging.
      if (task?.flash?.operation === 'storage-inventory' || readingStorage) return {};
      return awaitingSelection || canStageForBoard ? options.scope(board) : {};
    }

    function selectionTask(activeOnly: boolean) {
      const {task, awaitingSelection} = options.view();
      if (task && awaitingSelection && (!activeOnly || running(task))) return task.id;
    }

    function setBusy(value: boolean) {
      active = value;
      options.busy(value);
    }

    function reset() {
      clearTimeout(timer);
      download = null;
      restore = null;
      cancellation = null;
      retry = false;
      autoStarted = '';
    }

    function showDownload(task: Download) {
      progress(translate('下载镜像到控制机'), task.progress?.done, task.progress?.total);
    }

    function current(view: BoundView) {
      return options.current(view.board, view.sequence);
    }

    function polling(view: BoundView, id: string) {
      return current(view) && download?.id === id;
    }

    async function watchDownload(view: BoundView, id: string, receipt?: Download) {
      try {
        const task = receipt || (await request<{task?: Download}>('/api/task?id=' + encodeURIComponent(id))).task;
        if (!polling(view, id)) return;
        if (task?.id !== id) throw new Error('下载任务响应与请求不匹配');
        download = task;
        if (running(download)) {
          showDownload(download);
          timer = setTimeout(() => watchDownload(view, id), 700);
          return;
        }
        setBusy(false);
        reference(view.board, null);
        downloadRequest = null;
        if (download.state !== 'completed') throw new Error(options.errorMessage(download.error) || '镜像下载未完成');
        const artifact = download.result?.artifact;
        if (artifact?.state !== 'ready') throw new Error('镜像尚未准备好');
        artifact.preparation_task = download.result?.preparation_task;
        await options.downloaded(artifact);
      } catch (error) {
        if (!polling(view, id)) return;
        if (running(download) && unavailable(error)) {
          download = null;
          reference(view.board, null);
        }
        if (running(download)) {
          options.notice(reconnecting);
          timer = setTimeout(() => watchDownload(view, id), 1500);
        } else {
          retry = true;
          setBusy(false);
          status(errorText(error));
        }
      }
    }

    function follow(view: BoundView, task: Download) {
      download = task;
      setBusy(true);
      showDownload(task);
      // A lookup can already contain the final receipt after a disconnect.
      void watchDownload(view, task.id, task.kind === 'image-download' && !running(task) ? task : undefined);
    }

    async function resumeDownload(board: Board, sequence: number) {
      if (active || running(options.view().task) || (restore?.board === board && restore.sequence === sequence)) return;
      const id = reference(board);
      if (!id) return;
      const view = {...options.view(), board, sequence};
      const pending = () => current(view) && !active && !running(options.view().task) && reference(board) === id;
      clearTimeout(timer);
      restore = view;
      try {
        const result = await request<{task?: Download}>('/api/task?id=' + encodeURIComponent(id));
        if (!pending()) return;
        if (result.task?.id !== id || result.task.kind !== 'image-download') {
          reference(board, null);
          return;
        }
        status('');
        follow(view, result.task);
      } catch (error) {
        if (!pending()) return;
        if (unavailable(error)) {
          reference(board, null);
          status(errorText(error));
          return;
        }
        // A collector restart can interrupt the first lookup after a reload.
        status(reconnecting);
        timer = setTimeout(() => { if (pending()) void resumeDownload(board, sequence); }, 1500);
      } finally {
        if (restore === view) restore = null;
      }
    }

    async function downloadImage(automatic: boolean) {
      const view = options.view();
      const board = view.board;
      if (!board || view.busy || active || !options.canDownload()) return;
      const {url, sha256} = options.draft();
      if (!url) { status('请输入镜像 URL。'); return; }
      const identity = url + '\n' + sha256 + '\n' + JSON.stringify(options.scope(board));
      if (automatic && autoStarted === identity && !retry) return;
      options.invalidate();
      if (!/^https?:\/\/[^\s]+$/i.test(url)) { status('请输入有效的 HTTP 或 HTTPS 镜像链接。', true); return; }
      if (sha256 && !validDigest(sha256)) { status('SHA-256 必须为 64 位十六进制字符。', true); return; }
      autoStarted = identity;
      if (downloadRequest?.identity !== identity) downloadRequest = {identity, id:options.newRequestId()};
      retry = false;
      setBusy(true);
      status('');
      progress(translate('正在提交镜像下载任务…'));
      const bound = {...view, board};
      try {
        const payload = {...imageScope(board), url, sha256, request_id:downloadRequest.id, client_id:options.clientId};
        const taskId = board.target_id && selectionTask(false);
        const result = await request<{task: Download}>('/api/image-download', taskId ? {...payload, task_id:taskId} : payload);
        if (!current(bound)) return;
        reference(board, result.task.id);
        follow(bound, result.task);
      } catch (error) {
        if (!current(bound)) return;
        retry = true;
        setBusy(false);
        status(errorText(error) + '；重试将查询原请求。');
      }
    }

    async function cancelDownload() {
      const view = options.view(), board = view.board;
      if (!board || !download || !running(download) || cancellation && polling(cancellation.view, cancellation.downloadId)) return;
      const pending = {downloadId:download.id, view:{...view, board}};
      cancellation = pending;
      options.repaint();
      try {
        await request('/api/task-cancel', {id:pending.downloadId});
      } catch (error) {
        if (polling(pending.view, pending.downloadId)) status(errorText(error));
      } finally {
        if (cancellation === pending) {
          cancellation = null;
          if (polling(pending.view, pending.downloadId)) options.repaint();
        }
      }
    }

    async function stageFile(file: File, view: BoundView, binding: Scope, attempt: Upload, raw = false): Promise<Artifact> {
      const {signal} = attempt.controller;
      signal.throwIfAborted();
      attempt.sealing = false;
      options.repaint();
      const label = translate(raw ? '暂存 Fastboot 文件' : '上传镜像文件') + ' · ' + file.name;
      if (current(view)) progress(label, 0, file.size);
      let stagedId = '', sealed = false;
      try {
        const taskId = raw ? undefined : selectionTask(true);
        const staging = {...binding, name:file.name, size:file.size, ...(taskId ? {task_id:taskId} : {})};
        const {artifact} = binding.target_id || binding.key
          ? await request<{artifact: {id: string}}>('/api/artifact-create', staging)
          : await request<{artifact: {id: string}}>('/api/image-workspace', {action:'stage', ...staging});
        stagedId = artifact.id;
        for (let offset = 0; offset < file.size;) {
          signal.throwIfAborted();
          const chunk = new Uint8Array(await file.slice(offset, offset + chunkSize).arrayBuffer());
          signal.throwIfAborted();
          if (!chunk.length) throw new Error('本地文件读取失败');
          let raw = '';
          for (let i = 0; i < chunk.length; i++) raw += String.fromCharCode(chunk[i]);
          const appended = await request<{artifact: {received: number}}>('/api/artifact-append',
            {...binding, id:stagedId, offset, data_b64:btoa(raw)}, {signal});
          signal.throwIfAborted();
          offset += chunk.length;
          if (appended.artifact.received !== offset) throw new Error('暂存偏移不匹配');
          if (current(view)) progress(label, offset, file.size);
        }
        signal.throwIfAborted();
        attempt.sealing = true;
        options.repaint();
        if (current(view)) progress(translate(raw ? '正在校验文件' : '正在校验镜像') + ' · ' + file.name, file.size, file.size);
        const completed = await request<{artifact: Artifact; preparation_task?: Preparation}>('/api/artifact-seal',
          {...binding, id:stagedId, prepare_image:!raw && view.flow === 'normal'});
        if (completed.artifact.size !== file.size || !validDigest(completed.artifact.sha256))
          throw new Error('暂存文件校验失败');
        sealed = true;
        completed.artifact.preparation_task = completed.preparation_task;
        return completed.artifact;
      } finally {
        // Cleanup intentionally has its own request and survives the browser abort signal.
        if (stagedId && !sealed) await request('/api/artifact-delete', {...binding, id:stagedId}).catch((error: unknown) => {
          attempt.cleanupFailed = !(typeof error === 'object' && error && 'status' in error && error.status === 404);
        });
      }
    }

    async function upload(input: HTMLInputElement, companion?: (artifact: Artifact) => void) {
      const view = options.view(), board = view.board;
      if (!board || view.busy || active || !options.canUpload(!!companion)) return;
      const files = Array.from(input.files || []);
      if (board.card && (companion || files.length > 1)) {
        input.value = ''; status('制卡只用一份镜像，请勿同时选择固件包或其他文件。', true); return;
      }
      if (view.flow === 'ram' && (files.length !== 1 || !options.ramSource(files[0]))) {
        input.value = ''; status('请选择一个原始系统镜像包（tar.gz、tgz、tar 或 zip）。', true); return;
      }
      if (companion && files.length && (!options.firmwareSource(files[0].name) || /\.directory$/i.test(files[0].name))) {
        input.value = ''; status('请选择 tar.gz、tgz、tar 或 zip 固件包。', true); return;
      }
      if (!files.length) { status('请选择要上传的镜像文件。'); return; }
      const bound = {...view, board}, binding = imageScope(board);
      const attempt = {controller:new AbortController(), sealing:false, cleanupFailed:false};
      uploadAttempt = attempt;
      setBusy(true);
      options.invalidate();
      status('');
      try {
        const completed: Artifact[] = [];
        for (const file of files) {
          const artifact = await stageFile(file, bound, binding, attempt);
          if (!current(bound)) continue;
          if (companion) companion(artifact);
          else {
            completed.push(artifact);
            options.acceptUpload(artifact);
          }
        }
        if (current(bound)) {
          if (companion) status('');
          else options.uploaded(completed);
        }
      } catch (error) {
        if (!current(bound)) return;
        options.refreshUploadSelection();
        status(attempt.controller.signal.aborted ? (attempt.cleanupFailed
          ? '已取消上传，控制机尚未确认清理暂存文件。' : '已取消上传。') : errorText(error));
      } finally {
        if (current(bound)) {
          uploadAttempt = null;
          input.value = '';
          setBusy(false);
          if (!attempt.controller.signal.aborted) await options.afterUpload(!!companion, files.length);
        }
      }
    }

    function cancelUpload() {
      if (!uploadAttempt || uploadAttempt.sealing || uploadAttempt.controller.signal.aborted) return false;
      uploadAttempt.controller.abort();
      return true;
    }

    async function uploadPayload(file: File, use: (artifact: Artifact) => void) {
      const view = options.view(), board = view.board;
      if (!board || active || view.busy) return;
      const bound = {...view, board};
      const attempt = {controller:new AbortController(), sealing:false, cleanupFailed:false};
      uploadAttempt = attempt;
      setBusy(true);
      try {
        if (!file.size || file.size > 1024 ** 3) throw new Error('请选择大于 0 且不超过 1 GiB 的文件');
        const artifact = await stageFile(file, bound, {}, attempt, true);
        if (current(bound)) { use(artifact); status('文件已暂存'); }
      } catch (error) {
        if (current(bound)) status(attempt.controller.signal.aborted ? '已取消上传。' : errorText(error), true);
      } finally {
        if (current(bound)) { uploadAttempt = null; setBusy(false); }
      }
    }

    return {
      upload, uploadPayload, cancelUpload, downloadImage, cancelDownload, resumeDownload, reset,
      get active() { return active; },
      get retry() { return retry; },
      get downloading() { return running(download); },
      get cancelPending() { return !!cancellation && polling(cancellation.view, cancellation.downloadId); },
      get canCancelUpload() { return !!uploadAttempt && !uploadAttempt.sealing; },
      get cancellingUpload() { return !!uploadAttempt?.controller.signal.aborted; }
    };
  }

  return {createImageTransfer};
})(window);
