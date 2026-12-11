import type {Task, TaskContext} from './model';

export function adbRecoverable(task: Task | null | undefined, ctx: TaskContext | null | undefined) {
  return !!(task?.kind === 'adb-connect' && task.state === 'failed' && !!ctx?.serial
    && task.targets?.some(function (target) { return target.serial === ctx.serial && target.connection_id === ctx.connectionId; })
    && task.progress?.stages?.some(function (step) {
      return step.phase === 'adb-usb-transport-closed' && /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(step.endpoint || '');
    }));
}

export interface Confirmation {
  confirmed_stopped?: boolean;
  process_stopped_confirmed?: boolean;
  attempt_id?: string;
  previous_updated?: number;
  actor?: string;
  confirmed_at?: number;
  reason?: string;
}
export interface Snapshot {
  id: string;
  kind: string;
  updated?: number;
  state?: string;
  outcome?: string;
  result?: {cleanup_confirmed?: boolean; recovery_confirmation?: Confirmation};
}
export interface Attempt {
  id: string;
  kind: string;
  state?: string;
  outcome?: string;
  result?: {recovery_confirmation?: Confirmation};
  flash?: {attempt_id?: string; recovery_required?: boolean; recovery_confirmation?: Confirmation};
}

type RequestTask = <R extends object>(url: string, payload?: object) => Promise<R>;

export async function confirmAttempt<T extends Attempt>(request: RequestTask, original: T,
  scope: object, originalQuery: string, reason: string, actor = 'web'): Promise<T> {
  const attempt = original.flash?.attempt_id;
  const matches = (task?: T): task is T => {
    const details = task?.flash;
    const proof = details?.recovery_confirmation || task?.result?.recovery_confirmation;
    return !!task && task.id === original.id && task.kind === original.kind && task.state === original.state
      && task.outcome === original.outcome && details?.attempt_id === attempt && details?.recovery_required !== true
      && proof?.reason === reason && proof.actor === actor && (!proof.attempt_id || proof.attempt_id === attempt)
      && (proof.process_stopped_confirmed === true || proof.confirmed_stopped === true);
  };
  if (!attempt) throw new Error('请选择原恢复任务的执行编号');
  const confirmation = {attempt_id:attempt, reason, confirm_stopped:true};
  const imagePreparation = original.kind === 'image-prepare';
  const endpoint = imagePreparation ? '/api/image-prepare' : '/api/flash-recovery';
  const payload = imagePreparation ? {...confirmation, action:'recover', task_id:original.id} :
    {...scope, ...confirmation, id:original.id};
  try {
    const {task} = await request<{task?: T}>(endpoint, payload);
    if (matches(task)) return task;
  } catch (error) {
    const status = error instanceof Error && 'status' in error ? Number(error.status) : 0;
    if (status >= 400 && status < 500 && status !== 408) throw error;
  }
  try {
    const {task} = await request<{task?: T}>(originalQuery);
    if (matches(task)) return task;
  } catch {
    // The original task can still be inspected from the task history.
  }
  throw new Error('恢复占用尚未确认释放，请重新查询原任务。');
}

export async function confirm<T extends Snapshot>(
  request: <R extends object>(url: string, payload: object) => Promise<R>,
  original: Snapshot,
  reason: string,
): Promise<T> {
  if (!Number.isFinite(original.updated)) throw new Error('原任务版本不可用，请刷新任务详情');
  const {task} = await request<{task: T}>('/api/task-recovery', {
    id:original.id, expected_updated:original.updated, process_stopped_confirmed:true, reason,
  });
  const confirmation = task?.result?.recovery_confirmation;
  if (task?.id !== original.id || task.kind !== original.kind || task.state !== original.state
      || task.outcome !== original.outcome || task.result?.cleanup_confirmed !== false
      || confirmation?.confirmed_stopped !== true || confirmation.previous_updated !== original.updated
      || confirmation.reason !== reason) throw new Error('任务响应与请求不匹配');
  return task;
}

/* End a task that still reads as running although its worker has stopped.
   The collector refuses this while it still holds a worker for the task. */
export async function terminate<T extends {id: string; updated?: number; state?: string}>(
  request: <R extends object>(url: string, payload: object) => Promise<R>,
  original: {id: string; updated?: number},
  reason: string,
): Promise<T> {
  if (!Number.isFinite(original.updated)) throw new Error('原任务版本不可用，请刷新任务详情');
  const {task} = await request<{task: T}>('/api/task-recovery', {
    id:original.id, expected_updated:original.updated, process_stopped_confirmed:true, reason, force:true,
  });
  if (task?.id !== original.id || !['interrupted', 'cancelled'].includes(String(task.state)))
    throw new Error('任务响应与请求不匹配');
  return task;
}
