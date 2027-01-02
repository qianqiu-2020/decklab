import type {BoardContext, RequestResponse, Task, TaskContext, TaskFailure, TaskResult, TaskStart, WatchedTask} from './model';

export function taskRequestId() {
  return Array.from(window.crypto.getRandomValues(new Uint8Array(16)),
    value => value.toString(16).padStart(2, '0')).join('');
}

export function taskError(error: unknown): TaskFailure {
  if (error && typeof error === 'object' && 'message' in error && typeof error.message === 'string') {
    return error as TaskFailure;
  }
  return new Error(String(error));
}
export function lookup(labels: Record<string, string>, name?: string) {
  return name && Object.prototype.hasOwnProperty.call(labels, name) ? labels[name] : '';
}
export function opensTerminal(kind: string) {
  return kind === 'adb-connect' || kind === 'ssh-connect';
}

const states = { queued: '等待执行', running: '执行中', completed: '已完成', failed: '失败',
               cancelled: '已取消', interrupted: '已中断' };

export function stateLabel(state?: string) { return lookup(states, state); }
export function active(task: {state?: string}) { return task.state === 'queued' || task.state === 'running'; }
export function errorMessage(message?: string) {
  if (message === 'collector restarted during image preparation') return '工位重启，镜像准备中断。';
  if (message === 'terminal input already submitted; inspect the original terminal') {
    return '此输入已提交，未重复写入。请先查看原终端，确认上一次输入的结果。';
  }
  if (message === 'UART identification requires recovery') {
    return '上次识别未确认结束，串口仍被保留。请核实原操作已停止，再打开任务详情，点击「确认停止并释放串口」。';
  }
  if (message === 'UART identification in progress') {
    return '正在识别串口，请等待识别结束后再输入。';
  }
  if (message === 'pending UART is reserved for slot identification') {
    return '串口正被其他任务保留，请查看任务记录和恢复状态。';
  }
  if (message === 'execution lease requires recovery') {
    return '板卡执行占用待恢复。请联系工位管理员，核实原操作已停止后，在串口页点击「恢复执行占用」。';
  }
  if (message === 'release serial input before recovering the lease') {
    return '串口输入仍在使用。请原操作者停止操作并归还串口输入，再恢复执行占用。';
  }
  if (message === 'board task is still active') {
    return '板卡任务尚未结束，请查看任务记录。';
  }
  if (message === 'board operation or recovery hold is active') {
    return '板卡有操作正在执行或等待恢复。请先查看板卡的任务记录。';
  }
  if (message === 'board or USB endpoint is reserved by another task') {
    return '板卡或刷机 USB 正被其他任务占用。';
  }
  if (message === 'board control preflight failed; no control request sent') {
    return '发送前检查失败，未向控制器发出指令。请核对控制器连接和槽位配置。';
  }
  if (message === 'board control outcome unknown; inspect the original task and board before another action') {
    return '控制结果未确认。请先检查板卡当前状态和原任务回执，再执行下一次操作。';
  }
  if (message === 'insufficient free space for artifact') {
    return '控制机暂存空间不足或无法确认。请检查控制机磁盘的可用空间后重试。';
  }
  if (message === 'insufficient free space or cache quota') {
    return '控制机的刷机缓存空间或额度不足。请检查磁盘空间，或从「已下载」删除不用的镜像后重试。';
  }
  if (message === 'artifact quota exceeded') {
    return '控制机的文件缓存已达到额度上限。可从「已下载」复用镜像，或删除不用的镜像缓存后重试。';
  }
  return message;
}
export function createRequest(fetch: typeof window.fetch) {
  return async function request<T>(url: string, payload?: object, options?: RequestInit): Promise<T> {
    const response = await fetch(url, {...options, ...(payload ? {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload),
    } : {cache: 'no-store'})});
    const data: T & RequestResponse = await response.json();
    if (data.error || data.ok === false || response.ok === false) {
      const error: TaskFailure = new Error(errorMessage(data.error) || '任务请求失败');
      error.status = response.status;
      error.result = data;
      throw error;
    }
    return data;
  };
}

export function createClient(fetch: typeof window.fetch) {
  const request = createRequest(fetch);
  function watchResult<T extends WatchedTask, Result extends object>(task: T & {result?: Result}, ctx: TaskContext,
      onUpdate?: ((task: T) => void) | null, stillWatching?: () => boolean, missingResult?: Result) {
    return new Promise<Result | null>(function (resolve, reject) {
      const id = task?.id || '';
      // Wait briefly for the first probe progress instead of reading the
      // same queued receipt twice. Then return to the normal polling rate.
      const identifying = task?.kind === 'identify';
      const initialDelays = identifying ? [120, 500] : [];
      function schedule() {
        setTimeout(monitor, initialDelays.shift() ?? 1000);
      }
      function dismissed() {
        if (!stillWatching || stillWatching()) return false;
        resolve(null);
        return true;
      }
      function inspect(current: T & {result?: Result}) {
        if (!id || !current || current.id !== id || !current.state || !stateLabel(current.state)) {
          const error: TaskFailure = new Error('任务响应与请求不匹配');
          error.permanent = true;
          throw error;
        }
        if (onUpdate) {
          try { onUpdate(current); }
          catch (error) { const failure = taskError(error); failure.permanent = true; throw failure; }
        }
        // The original receipt remains interrupted while the collector checks
        // its worker. Keep polling that ID until the retry link is committed.
        if (active(current) || (current.kind === 'image-prepare' && current.state === 'interrupted' &&
            current.image_recovery_pending === true)) return false;
        if (current.state === 'completed') resolve(current.result || missingResult || null);
        else {
          var failure: TaskFailure = new Error(errorMessage(current.error) || stateLabel(current.state) || '任务失败');
          failure.result = current.result; failure.taskId = id; failure.task = current; failure.permanent = true; reject(failure);
        }
        return true;
      }
      function monitor() {
        if (dismissed()) return;
        request<{task: T & {result?: Result}}>('/api/task?id=' + encodeURIComponent(id) + '&key=' + encodeURIComponent(ctx.key)
          + (ctx.serial ? '&serial=' + encodeURIComponent(ctx.serial) : '')
          + (ctx.targetId ? '&target_id=' + encodeURIComponent(ctx.targetId) : '')).then(function (data) {
          if (!dismissed() && !inspect(data.task)) schedule();
        }).catch(function (error: unknown) {
          if (dismissed()) return;
          const failure = taskError(error);
          if (failure.permanent || [401, 403, 404].includes(failure.status || 0)) { reject(failure); return; }
          // Losing a network response does not stop the collector or justify replay.
          setTimeout(monitor, 2000);
        });
      }
      try {
        if (dismissed() || inspect(task)) return;
        if (identifying && task.state === 'queued') schedule();
        else monitor();
      } catch (error) { reject(error); }
    });
  }
  function watch(task: Task, ctx: TaskContext, onUpdate?: (task: Task) => void, stillWatching?: () => boolean) {
    return watchResult<Task, TaskResult>(task, ctx, onUpdate, stillWatching, {ok:true});
  }
  function start<T extends WatchedTask = Task>(payload: TaskStart, onUpdate?: (task: T) => void, ctx?: TaskContext,
      recovery?: {query: URLSearchParams; matches(task: T): boolean; requireMatchingSubmission?: boolean},
      stillWatching?: () => boolean) {
    // Never retry a start whose response was lost: execution may already exist.
    // Keep credentials out of the watcher that can survive for a long task.
    const {kind, request_id: requestId, connection_id: connectionId} = payload;
    var watchContext = ctx || { key: String(payload.key), serial: payload.serial };
    function matchesOriginal(task: T | undefined) {
      return !!task?.id && task.request_id === requestId && task.kind === kind && (!recovery || recovery.matches(task));
    }
    return request<{task: T & {result?: TaskResult}}>('/api/task-start', payload).then(data => {
      if (recovery?.requireMatchingSubmission && !matchesOriginal(data.task)) throw new Error('任务回执与原请求不匹配。');
      return data;
    }).catch(async function (error: unknown) {
      // A missing start response cannot tell us whether execution began.
      const failure = taskError(error);
      if (requestId && (opensTerminal(kind) || recovery)
          && (!failure.result || failure.status === 408 || (failure.status || 0) >= 500)) {
        const query = new URLSearchParams(recovery?.query);
        query.set('request_id', requestId);
        if (!recovery && connectionId) query.set('connection_id', connectionId);
        try {
          const original = await request<{task: T & {result?: TaskResult}}>('/api/task?' + query);
          if (matchesOriginal(original.task)) return original;
        } catch {
          // Leave an unconfirmed submission in the task history.
        }
        failure.submissionUnknown = true;
      }
      if (!failure.result) failure.submissionUnknown = true;
      throw failure;
    }).then(function (data) {
      return watchResult<T, TaskResult>(data.task, watchContext, onUpdate, stillWatching, {ok:true});
    });
  }
  function readSerialPage(board: BoardContext, connectionId: string, offset: number) {
    const query = new URLSearchParams({
      sid:'serial', window:'page', off:String(offset), wait:'0', max_bytes:'65536',
      connection_id:connectionId, key:board.key, serial:board.serial,
    });
    return request<{data_b64: string; off: number; alive: boolean; more: boolean; gap?: boolean}>(
      '/api/session?' + query);
  }

  return {request, watch, watchResult, start, readSerialPage};
}
