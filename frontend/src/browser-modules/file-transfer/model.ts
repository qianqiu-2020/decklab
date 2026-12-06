import type {TaskContext, TaskResult, TransferRates, TransferRoute} from '../tasks/model';

export interface Board {key: string; serial?: string; connection_id?: string; alive?: boolean}
export interface TransferContext extends TaskContext {connection_id?: string}
export interface Endpoint {
  channel?: string;
  device?: string;
  serial?: string;
  path?: string;
  name?: string;
  state?: string;
  bytes?: number;
  attempted_bytes?: number;
  verified_bytes?: number;
  started_at?: number;
  finished_at?: number;
}
export interface TransferReceipt {
  source?: Endpoint;
  destination?: Endpoint;
  total_bytes?: number;
  sha256?: string;
  failed_side?: 'source' | 'destination';
  failed_operation?: string;
  rate_diagnostics?: TransferRates;
  stages?: {phase: string; at?: number}[];
}
export interface TransferResult extends TaskResult {
  source_device?: string;
  destination_device?: string;
  transfer?: TransferReceipt;
}
interface TransferProgress extends TransferRoute {phase?: string; total?: number; done?: number; transfer?: TransferReceipt}
export interface TransferTask {
  id: string;
  kind: string;
  state: string;
  request_id?: string;
  actor?: string;
  created?: number;
  updated?: number;
  error?: string;
  cancel_requested?: boolean;
  progress?: TransferProgress;
  result?: TransferResult;
  targets?: {serial?: string; connection_id?: string; resolved_serial?: string}[];
}
export interface DeviceScope {key: string; serial: string; actor: 'web'}
interface TransferSource extends DeviceScope {connection_id?: string; path: string}
export type TaskPayload = TransferSource & (
  {kind: 'file-download'; channel: string}
  | {kind: 'file-upload'; channel: string; overwrite: boolean; artifact_id: string}
  | {kind: 'file-copy'; source_channel: string; destination_channel: string; to_key: string;
     to_serial: string; to_connection_id?: string; to_path: string; overwrite: boolean}
);

export function number(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0;
}

export function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
export function hasTask(error: unknown) {
  return error instanceof Error && !!(error as Error & {task?: TransferTask}).task;
}

export function labelFor(labels: Record<string, string>, key?: string) {
  return key && Object.prototype.hasOwnProperty.call(labels, key) ? labels[key] : undefined;
}

export function duration(seconds: number) {
  if (!Number.isFinite(seconds)) return '计算中';
  seconds = Math.max(0, Math.ceil(seconds));
  if (seconds < 60) return seconds + ' 秒';
  var minutes = Math.floor(seconds / 60);
  return (minutes >= 60 ? Math.floor(minutes / 60) + ' 小时 ' : '')
    + (minutes % 60) + ' 分 ' + (seconds % 60) + ' 秒';
}
