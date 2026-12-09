export interface Resource {
  id: string; node_id: string; serial: string; model: string; node_name: string;
  capabilities: string[]; online: boolean; conflict: boolean; paused: boolean; available: boolean;
  identity_status?: 'current' | 'previous-station' | 'not-connected' | 'possibly-duplicate';
  maintenance?: 'available' | 'disabled' | 'offline' | 'paused' | 'address-unavailable' | 'binding-unavailable';
}
export interface NodeSummary {
  id: string; name: string; pool: string; online: boolean; paused: boolean; revoked: boolean; version?: string;
}
export interface Allocation {
  id: string; state: string; model: string; serial: string | null; capabilities: string[]; expires: number | null;
  node_id: string | null; resource_id: string | null;
  task_serial_archive?: boolean;
}
interface LogCursor {offset: number; revision: string}
export interface Receipt {
  data_b64?: string; gap?: boolean; off?: number; alive?: boolean; session_id?: string; task_id?: string; error?: string;
  data?: string; limited?: boolean; next?: LogCursor | null;
}
export interface Command {id: string; allocation_id: string; kind: string; status: string; result?: Receipt}

export const operationOptions = [
  ['task-start', '执行任务'], ['flash-capabilities', '读取刷机能力'],
  ['flash-preview-selection', '预览待确认的刷机分区'], ['flash-confirm-selection', '确认分区并继续刷写'],
  ['task-get', '查询任务'], ['task-serial-log', '读取任务串口归档'], ['terminal-open', '打开终端'], ['terminal-read', '读取终端'],
  ['terminal-write', '发送终端输入'], ['terminal-close', '关闭终端'],
] as const;
export type Operation = typeof operationOptions[number][0];
const operationNames: Record<string, string> = {
  ...Object.fromEntries(operationOptions), claim: '工位占用', renew: '续租', release: '释放', 'flash-selection': '刷机分区选择',
};
export const states: Record<string, string> = {
  queued: '排队中', claiming: '等待工位确认', active: '已分配', releasing: '正在释放',
  released: '已释放', recovery: '待核实', ok: '已确认', sent: '等待回执', failed: '失败', busy: '占用中', unknown: '结果待核实',
};
export function operationDraft() {
  return {taskKind: '', params: '{}', taskId: '', layoutDigest: '', selections: '[]', planId: '',
    channel: 'serial', sessionId: '', offset: '0', text: ''};
}
export type OperationDraft = ReturnType<typeof operationDraft>;
export type DraftField = keyof OperationDraft;

export function allocationTitle(item: Allocation) {
  return [states[item.state] || item.state, item.model || item.serial || '任意板型', item.id.slice(0, 8)].join(' · ');
}

export function commandTitle(item: Command) {
  return [operationNames[item.kind] || item.kind, states[item.status] || item.status, item.id.slice(0, 8)].join(' · ');
}

export function leaseOpen(item: Allocation) {
  return (item.expires ?? 0) * 1000 > Date.now();
}

export function assignedResource(resources: Resource[], allocation?: Allocation) {
  if (allocation?.state !== 'active' || !leaseOpen(allocation)) return;
  return resources.find(resource => resource.node_id === allocation.node_id && resource.id === allocation.resource_id);
}

export function maintenanceAvailable(resource: Resource) {
  if (resource.maintenance) return resource.maintenance === 'available';
  return resource.online && !resource.conflict && !resource.paused && resource.capabilities.includes('board-maintainer');
}

export function leaseMaintenanceAvailable(resource: Resource | undefined) {
  return Boolean(resource && maintenanceAvailable(resource) && resource.capabilities.includes('board-lease-maintainer'));
}

export function allows(item: Allocation | undefined, kind: Operation) {
  if (kind === 'task-serial-log') return item?.state === 'active' && item.task_serial_archive === true
    && leaseOpen(item) && item.capabilities.includes('serial');
  return item?.state === 'active' || item?.state === 'recovery'
    && (kind === 'task-get' || kind === 'terminal-close' || kind === 'terminal-read' && leaseOpen(item));
}

export function receiptFollow(command: Command | undefined) {
  const receipt = command?.result;
  if (!command || !receipt) return;
  if (command.kind === 'task-serial-log') {
    if (receipt.task_id && receipt.next) return {
      kind: 'task-serial-log' as const, args: {task_id: receipt.task_id, cursor: receipt.next}, label: '读取下一段归档',
    };
    return;
  }
  if (receipt.session_id) return {
    kind: 'terminal-read' as const, args: {session_id: receipt.session_id, offset: receipt.off ?? 0},
    label: typeof receipt.data_b64 === 'string' ? '读取下一段输出' : '读取会话输出',
  };
  if (receipt.task_id) return {kind: 'task-get' as const, args: {task_id: receipt.task_id}, label: '查询任务状态'};
}

export function operationArgs(kind: Operation, f: FormData): [string, object] {
  const value = (name: DraftField) => String(f.get(name) ?? '');
  switch (kind) {
    case 'flash-capabilities': return [kind, {}];
    case 'flash-preview-selection':
      return ['flash-selection', {task_id: value('taskId').trim(), layout_digest: value('layoutDigest').trim(),
        preview: true, selections: JSON.parse(value('selections') || '[]')}];
    case 'flash-confirm-selection':
      return ['flash-selection', {task_id: value('taskId').trim(), layout_digest: value('layoutDigest').trim(),
        preview: false, plan_id: value('planId').trim()}];
    case 'task-start':
      return [kind, {kind: value('taskKind').trim(), params: JSON.parse(value('params') || '{}')}];
    case 'task-get':
    case 'task-serial-log': return [kind, {task_id: value('taskId').trim()}];
    case 'terminal-open': return [kind, {channel: value('channel')}];
    case 'terminal-read': return [kind, {session_id: value('sessionId').trim(), offset: Number(value('offset'))}];
    case 'terminal-write': return [kind, {session_id: value('sessionId').trim(), text: value('text')}];
    case 'terminal-close': return [kind, {session_id: value('sessionId').trim()}];
  }
}
