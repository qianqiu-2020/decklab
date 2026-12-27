import type {Task} from '../tasks/model';
import type {Session, View} from './model';

interface AdbFailure extends Error {taskId?: string; task?: Task; submissionUnknown?: boolean}
interface AdbResult {ok?: boolean; sid?: string; ip?: string; error?: string; share_creator?: string; collaborator?: Session['collaborator']}
interface AdbOptions {
  supported?(): boolean;
  current(): View | null;
  currentConnection(view: View, connectionId: string): boolean;
  canRecover(): boolean;
  recoverable(task: Task, view: View): boolean;
  run(view: View, recovery?: {recover_from: string}): Promise<AdbResult | null>;
  sessions(): Session[];
  open(sid: string): void;
  refreshTabs(): void;
  showStatus(view: View, message: string, taskId?: string, retry?: () => void): void;
}

function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }

export function createAdbConnection(options: AdbOptions) {
  const pending = new Set<string>();
  function canConnect(view: View) {
    const connection = view.connectionId;
    return options.supported?.() !== false && !!(view.serial && connection &&
      options.currentConnection(view, connection) && !pending.has(connection));
  }
  function mayRecover(view: View, task: Task) {
    return options.canRecover() && options.recoverable(task, view);
  }
  function recover(view: View | null, task: Task) {
    if (view && mayRecover(view, task)) void connect(view, task.id);
  }
  async function connect(view: View, recoverFrom?: string) {
    const connection = view.connectionId;
    if (!connection || !canConnect(view)) return;
    pending.add(connection);
    options.refreshTabs();
    options.showStatus(view, recoverFrom ? '正在恢复 USB ADB…' : '正在连接 USB ADB…');
    try {
      const result = await options.run(view, recoverFrom ? {recover_from: recoverFrom} : undefined);
      if (!options.currentConnection(view, connection)) return;
      if (!result?.ok || !result.sid) throw new Error(result?.error || 'ADB 连接失败');
      const sid = result.sid;
      const sessions = options.sessions();
      if (!sessions.some(session => session.sid === sid)) {
        sessions.push({sid, kind:'adb', actor:'web', ip:result.ip, share_creator:result.share_creator, collaborator:result.collaborator});
      }
      options.open(sid);
    } catch (error) {
      if (!options.currentConnection(view, connection)) return;
      const failure = error && typeof error === 'object' && 'message' in error
        ? error as AdbFailure : undefined;
      const task = failure?.task;
      const retry = !recoverFrom && task && mayRecover(view, task)
        ? () => recover(view, task) : undefined;
      options.showStatus(view, failure?.submissionUnknown ? '连接可能仍在后台执行，请先查看任务记录'
        : errorMessage(error), failure?.taskId, retry);
    } finally {
      pending.delete(connection);
      if (options.current()?.connectionId === connection) options.refreshTabs();
    }
  }
  return {canConnect, connect: (view: View) => { void connect(view); }, recover};
}
