namespace DeckLabTaskRecovery {
  export interface Confirmation {
    confirmed_stopped?: boolean;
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
}
